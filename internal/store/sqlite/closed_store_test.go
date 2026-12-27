// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package sqlite

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"testing"

	"github.com/joinsider/pulsequorum/internal/store"
)

// closedArgs builds zero values for the parameters of a method. A context is
// the test context, and a function parameter returns zero values, so the
// method is never called back.
func closedArgs(t *testing.T, m reflect.Method) []reflect.Value {
	t.Helper()
	ctxType := reflect.TypeOf((*context.Context)(nil)).Elem()
	args := make([]reflect.Value, 0, m.Type.NumIn()-1)
	args = append(args, reflect.ValueOf(t.Context()))
	for i := 2; i < m.Type.NumIn(); i++ {
		in := m.Type.In(i)
		switch {
		case in == ctxType:
			args = append(args, reflect.ValueOf(t.Context()))
		case in.Kind() == reflect.Slice:
			// One element, so that the method has work to refuse.
			sl := reflect.MakeSlice(in, 1, 1)
			args = append(args, sl)
		case in == reflect.TypeOf((*io.Reader)(nil)).Elem():
			args = append(args, reflect.ValueOf(bytes.NewReader(nil)))
		case in.Kind() == reflect.Func:
			fn := reflect.MakeFunc(in, func(out []reflect.Value) []reflect.Value {
				res := make([]reflect.Value, len(out))
				for j, o := range out {
					res[j] = reflect.Zero(o.Type())
				}
				return res
			})
			args = append(args, fn)
		default:
			args = append(args, reflect.Zero(in))
		}
	}
	return args
}

// answersWithoutStore lists the methods that answer zero arguments without a
// query, by design, so the closed-store check does not apply to them.
var answersWithoutStore = map[string]string{
	"GetTenantByOrg":   "an empty organization ID is always not found (ADR 0027)",
	"ListRollupsBatch": "a query without monitor IDs is answered without a query",
}

// assertClosedFails calls every method of the store that returns an error and
// checks that the error is a real failure: a closed store never answers as if
// the data were absent or the change were made.
func assertClosedFails(t *testing.T, s any) {
	t.Helper()
	v := reflect.ValueOf(s)
	errType := reflect.TypeOf((*error)(nil)).Elem()
	checked := 0
	for i := range v.NumMethod() {
		m := v.Type().Method(i)
		lastOut := m.Type.NumOut() - 1
		if lastOut < 0 || m.Type.Out(lastOut) != errType {
			continue
		}
		if m.Name == "Close" {
			continue
		}
		if reason, ok := answersWithoutStore[m.Name]; ok {
			t.Logf("%s: %s", m.Name, reason)
			continue
		}
		checked++
		t.Run(m.Name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("%s panicked on a closed store: %v", m.Name, r)
				}
			}()
			out := v.Method(i).Call(closedArgs(t, m))
			err, _ := out[lastOut].Interface().(error)
			if err == nil {
				t.Fatalf("%s returned no error on a closed store", m.Name)
			}
			if errors.Is(err, store.ErrNotFound) {
				t.Errorf("%s on a closed store = %v, want the database failure", m.Name, err)
			}
		})
	}
	if checked == 0 {
		t.Fatal("no method with an error result was checked")
	}
}

// TestStateStoreFailsWhenClosed: after Close, no state read or write succeeds.
func TestStateStoreFailsWhenClosed(t *testing.T) {
	t.Parallel()
	s, err := OpenState(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	assertClosedFails(t, s)
}

// TestMetricsStoreFailsWhenClosed: after Close, no metrics read or write succeeds.
func TestMetricsStoreFailsWhenClosed(t *testing.T) {
	t.Parallel()
	m, err := OpenMetrics(t.Context(), t.TempDir(), MetricsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	assertClosedFails(t, m)
}
