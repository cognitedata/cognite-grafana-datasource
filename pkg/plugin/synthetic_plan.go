package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/cognitedata/cognite-grafana-datasource/pkg/cdf"
)

const (
	syntheticItemsPerRequest      = 10
	syntheticReferencesPerRequest = 100
	// Bound amplification when the same long identifier occurs in many outputs.
	maxSyntheticPlanBytes = 16 << 20
)

type syntheticPlan struct {
	Expressions       []string
	Scopes            []map[string]any
	Counts            map[string]int
	Warnings          []string
	ReferencesPerItem int
}

// Every output substitutes the same number of references. Count them from
// the syntax tree so quoted identifiers and map literals cannot affect batching.
func (p *syntheticPlan) chunks() [][]string {
	if len(p.Expressions) == 0 {
		return nil
	}
	size := min(syntheticItemsPerRequest, syntheticReferencesPerRequest/p.ReferencesPerItem)
	return cdf.Chunk(p.Expressions, size)
}

func (d *Datasource) planSyntheticQuery(ctx context.Context, auth string, q cdmSyntheticQuery, mode, granularity string) (*syntheticPlan, error) {
	if trimJSSpace(q.Expression) == "" {
		return nil, errors.New("The expression is empty.")
	}
	expr, err := parseSyntheticExpression(q.Expression)
	if err != nil {
		return nil, err
	}
	usage := syntheticUsageOf(expr)
	if len(usage.names) == 0 {
		return nil, errors.New("The expression uses no variables.")
	}
	if usage.template != "" {
		return nil, fmt.Errorf("Dashboard variable %s is not defined.", usage.template)
	}
	// Each combined occurrence needs at least one series, even before lookup.
	minimum := 0
	for _, name := range usage.names {
		minimum += usage.direct[name] + usage.combined[name]
	}
	if minimum > syntheticReferencesPerRequest {
		return nil, fmt.Errorf("The expression requires at least %d time series; CDF takes at most %d per request. Simplify the expression.", minimum, syntheticReferencesPerRequest)
	}
	resolved, warnings, err := d.resolveSyntheticVariables(ctx, auth, q.Variables, usage.names, q.View)
	if err != nil {
		return nil, err
	}
	plan, err := usage.expand(ctx, expr, resolved, mode, granularity)
	if err != nil {
		return nil, err
	}
	plan.Warnings = warnings
	return plan, nil
}

func (t syntheticTerm) combining() bool {
	switch t.call {
	case "avg", "min", "max", "sum":
		return true
	}
	return false
}

func (t syntheticTerm) combinedVariable() string {
	if t.combining() && len(t.args) == 1 && len(t.args[0]) == 1 {
		ref := t.args[0][0].reference
		if !ref.Template {
			return ref.Name
		}
	}
	return ""
}

type syntheticUsage struct {
	names            []string
	template         string
	direct, combined map[string]int
	singleInputs     []syntheticTerm
}

// In A - avg(A), A selects one series on the left and all series on the right.
// Only names used exclusively as combined inputs stay locked in every scope.
func syntheticUsageOf(expr syntheticExpr) syntheticUsage {
	u := syntheticUsage{direct: map[string]int{}, combined: map[string]int{}}
	var visit func(syntheticExpr)
	visit = func(e syntheticExpr) {
		for _, t := range e {
			if t.reference.Template {
				if u.template == "" {
					u.template = t.reference.Name
				}
				continue
			}
			name := t.reference.Name
			combined := t.combinedVariable()
			if combined != "" {
				name = combined
			}
			if name != "" {
				if u.direct[name]+u.combined[name] == 0 {
					u.names = append(u.names, name)
				}
				if combined != "" {
					u.combined[name]++
				} else {
					u.direct[name]++
				}
				continue
			}
			if t.combining() && len(t.args) == 1 {
				u.singleInputs = append(u.singleInputs, t)
			}
			for _, arg := range t.args {
				visit(arg)
			}
		}
	}
	visit(expr)
	return u
}

func (u syntheticUsage) validateInputs(resolved map[string]resolvedSyntheticVariable) error {
	for _, t := range u.singleInputs {
		names := syntheticUsageOf(t.args[0]).names
		invalid := t.call != "sum"
		for _, name := range names {
			if len(resolved[name].Instances) > 1 {
				invalid = true
				break
			}
		}
		if invalid {
			name := u.names[0]
			if len(names) > 0 {
				name = names[0]
			}
			return fmt.Errorf("%s(%s) needs a variable on its own or at least two inputs, such as %s(%s).", t.call, t.args[0].compose(nil), t.call, name)
		}
	}
	return nil
}

func syntheticList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

func (u syntheticUsage) expand(ctx context.Context, expr syntheticExpr, resolved map[string]resolvedSyntheticVariable, mode, granularity string) (*syntheticPlan, error) {
	if err := u.validateInputs(resolved); err != nil {
		return nil, err
	}
	p := &syntheticPlan{Counts: map[string]int{}}
	var multi, counts []string
	outputs := 1
	for _, name := range u.names {
		n := len(resolved[name].Instances)
		p.Counts[name] = n
		p.ReferencesPerItem += u.direct[name] + u.combined[name]*n
		if u.direct[name] > 0 && n > 1 {
			multi = append(multi, name)
			counts = append(counts, strconv.Itoa(n))
			outputs = n
		}
	}
	if len(multi) > 1 {
		return nil, fmt.Errorf("Variables %s each match several time series (%s). Only one variable can. Use avg(), sum(), min() or max() on the others, or narrow their filters.", syntheticList(multi), syntheticList(counts))
	}
	if mode == "aggregate" {
		for _, name := range u.names {
			switch agg := resolved[name].Variable.effectiveAggregate(); agg {
			case "average", "interpolation", "stepInterpolation":
			default:
				return nil, fmt.Errorf("Variable %s: synthetic time series don't support the %q aggregate. Use Average, Interpolation or Step Interpolation.", name, agg)
			}
		}
		var err error
		granularity, err = toSyntheticGranularity(granularity)
		if err != nil {
			return nil, err
		}
	}
	if p.ReferencesPerItem > syntheticReferencesPerRequest {
		return nil, fmt.Errorf("The expression uses %d time series; CDF takes at most %d per request. Narrow the filters of the combined variables.", p.ReferencesPerItem, syntheticReferencesPerRequest)
	}
	refs := map[string][]string{}
	remaining := maxSyntheticPlanBytes
	for _, name := range u.names {
		v := resolved[name]
		for _, inst := range v.Instances {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			ref := formatSyntheticRef(inst, v.Variable, mode, granularity)
			// Combined occurrences repeat in every output. A direct occurrence
			// repeats only if another variable supplies the fan-out.
			uses := u.combined[name]*outputs + u.direct[name]*(outputs/len(v.Instances))
			if len(ref) > remaining/uses {
				return nil, errSyntheticPlanSize
			}
			remaining -= len(ref) * uses
			refs[name] = append(refs[name], ref)
		}
	}
	total := 0
	for i := 0; i < outputs; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		scope := make(map[string]any, len(u.names))
		selected := make(map[string]string, len(u.names))
		for _, name := range u.names {
			instances := resolved[name].Instances
			if u.direct[name] == 0 {
				scope[name] = instances
				continue
			}
			idx := 0
			if len(instances) > 1 {
				idx = i
			}
			scope[name] = instances[idx]
			selected[name] = refs[name][idx]
		}
		expression := composeSyntheticOutput(expr, refs, selected)
		total += len(expression)
		if total > maxSyntheticPlanBytes {
			return nil, errSyntheticPlanSize
		}
		p.Expressions = append(p.Expressions, expression)
		p.Scopes = append(p.Scopes, scope)
	}
	return p, nil
}

var errSyntheticPlanSize = errors.New("Expanded synthetic expressions exceed 16 MiB. Narrow the filters or simplify the expression.")

func composeSyntheticOutput(expr syntheticExpr, refs map[string][]string, selected map[string]string) string {
	replace := func(t syntheticTerm) (string, bool) {
		if name := t.combinedVariable(); name != "" {
			all := refs[name]
			if t.call == "sum" {
				return "(" + strings.Join(all, " + ") + ")", true
			}
			if len(all) == 1 {
				return all[0], true
			}
			return t.call + "(" + strings.Join(all, ", ") + ")", true
		}
		ref, ok := selected[t.reference.Name]
		return ref, ok
	}
	var out strings.Builder
	expr.writeTo(&out, replace, true)
	return out.String()
}

func (row syntheticVariable) effectiveAggregate() string {
	if row.Aggregate == nil {
		return "average"
	}
	return *row.Aggregate
}

func formatSyntheticRef(inst map[string]any, row syntheticVariable, mode, granularity string) string {
	var b strings.Builder
	field := func(key, value string) {
		if b.Len() > len("ts{") {
			b.WriteString(", ")
		}
		b.WriteString(key)
		b.WriteByte('=')
		if strings.Contains(value, "'") {
			var quoted strings.Builder
			enc := json.NewEncoder(&quoted)
			enc.SetEscapeHTML(false)
			_ = enc.Encode(value)
			b.WriteString(strings.TrimSuffix(quoted.String(), "\n"))
		} else {
			b.WriteByte('\'')
			b.WriteString(value)
			b.WriteByte('\'')
		}
	}
	b.WriteString("ts{")
	field("space", stringProp(inst["space"]))
	field("externalId", stringProp(inst["externalId"]))
	if mode == "aggregate" {
		field("aggregate", row.effectiveAggregate())
		field("granularity", granularity)
	}
	if row.TargetUnit != "" {
		field("targetUnit", row.TargetUnit)
	} else if row.TargetUnitSystem != "" {
		field("targetUnitSystem", row.TargetUnitSystem)
	}
	b.WriteByte('}')
	return b.String()
}

// Promote only whole units, without multiplying a potentially large input.
func toSyntheticGranularity(input string) (string, error) {
	s := trimJSSpace(input)
	units := "smhd"
	if len(s) > 1 {
		i := strings.IndexByte(units, s[len(s)-1])
		digits := strings.TrimRightFunc(s[:len(s)-1], isJSSpace)
		amount, err := strconv.ParseUint(digits, 10, 64)
		if i >= 0 && err == nil && amount > 0 {
			limits := [...]uint64{120, 120, 100000, 100000}
			factors := [...]uint64{60, 60, 24}
			for ; i < len(units); i++ {
				if amount <= limits[i] {
					return fmt.Sprintf("%d%c", amount, units[i]), nil
				}
				if i >= len(factors) || amount%factors[i] != 0 {
					break
				}
				amount /= factors[i]
			}
		}
	}
	return "", fmt.Errorf("Synthetic time series don't support the granularity %q. Use a whole number of s, m, h or d, at most 120s, 120m, 100000h or 100000d.", input)
}
