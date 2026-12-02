package plugin

import (
	"time"

	"github.com/grafana/grafana-plugin-sdk-go/data"
)

func newNullableTimeField(name string, n int, at func(i int) any) *data.Field {
	vals := make([]*time.Time, n)
	for i := 0; i < n; i++ {
		if t, ok := parseTableDateValue(at(i)); ok {
			tc := t
			vals[i] = &tc
		}
	}
	return data.NewField(name, nil, vals)
}

func newNullableBoolField(name string, n int, at func(i int) any) *data.Field {
	vals := make([]*bool, n)
	for i := 0; i < n; i++ {
		if b, ok := at(i).(bool); ok {
			bc := b
			vals[i] = &bc
		}
	}
	return data.NewField(name, nil, vals)
}

func newNullableFloatField(name string, n int, at func(i int) any) *data.Field {
	vals := make([]*float64, n)
	for i := 0; i < n; i++ {
		if f, ok := number(at(i)); ok {
			fc := f
			vals[i] = &fc
		}
	}
	return data.NewField(name, nil, vals)
}

func newNullableStringField(name string, n int, at func(i int) any, format func(any) string) *data.Field {
	vals := make([]*string, n)
	for i := 0; i < n; i++ {
		v := at(i)
		if v == nil {
			continue
		}
		s := format(v)
		vals[i] = &s
	}
	return data.NewField(name, nil, vals)
}
