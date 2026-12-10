package plugin

import "strings"

// Preserve pair order and repeated properties, including multiple bounds on a range.
type syntheticFilterPair struct {
	Path   string `json:"path"`
	Filter string `json:"filter"`
	Value  any    `json:"value"`
}

func parseSyntheticFilter(input string) ([]syntheticFilterPair, error) {
	return parseSyntheticInput(input, true, func(p *syntheticParser) ([]syntheticFilterPair, error) {
		if p.input == "" {
			return []syntheticFilterPair{}, nil
		}
		return p.pairs(0)
	})
}

func (p *syntheticParser) pairs(depth syntheticExpressionDepth) ([]syntheticFilterPair, error) {
	var pairs []syntheticFilterPair
	for {
		path, op, ok := p.pairHeader()
		if !ok {
			return nil, p.syntax()
		}
		value, err := p.literal(depth, op)
		if err != nil {
			return nil, err
		}
		pairs = append(pairs, syntheticFilterPair{path, op, value})
		if !p.comma() {
			return pairs, nil
		}
	}
}

// Collections in filter values and map arguments use the same pairs.ne grammar.
func (p *syntheticParser) collection(depth syntheticExpressionDepth, object bool) (any, error) {
	child, err := depth.descend()
	if err != nil {
		return nil, err
	}
	if object {
		if p.spaced("}") {
			return map[string]any{}, nil
		}
		pairs, err := p.pairs(child)
		if err != nil {
			return nil, err
		}
		if !p.spaced("}") {
			return nil, p.syntax()
		}
		return pairs, nil
	}
	values := []any{}
	if p.spaced("]") {
		return values, nil
	}
	for {
		value, err := p.literal(child, "=")
		if err != nil {
			return nil, err
		}
		values = append(values, value)
		if !p.comma() {
			break
		}
	}
	if !p.spaced("]") {
		return nil, p.syntax()
	}
	return values, nil
}

type syntheticFilterGroups struct {
	Synthetic []syntheticFilterPair
	Server    []syntheticFilterPair
	Local     []syntheticFilterPair
}

func splitSyntheticFilters(pairs []syntheticFilterPair) syntheticFilterGroups {
	var groups syntheticFilterGroups
	for _, pair := range pairs {
		if pair.Filter == "=" {
			switch pair.Path {
			case "granularity", "aggregate", "alignment", "targetUnit", "targetUnitSystem":
				groups.Synthetic = append(groups.Synthetic, pair)
				continue
			}
		}
		// Null comparisons are existence checks even on dotted paths. The compiler
		// validates whether the property can be addressed by CDF.
		nestedInequality := pair.Filter == "!=" && pair.Value != nil && strings.Contains(pair.Path, ".")
		if pair.Filter == "=~" || pair.Filter == "!~" || nestedInequality {
			groups.Local = append(groups.Local, pair)
		} else {
			groups.Server = append(groups.Server, pair)
		}
	}
	return groups
}
