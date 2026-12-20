package abi

import (
	"reflect"
	"testing"

	pq "git.tuxbase.com/bigpod/pggolib-c"
)

func TestLayouts(t *testing.T) {
	for _, pair := range layouts {
		g, c := reflect.TypeOf(pair[0]), reflect.TypeOf(pair[1])
		if c.Size() == 0 {
			continue
		} // OAuth structure absent in older headers.
		t.Run(g.Name(), func(t *testing.T) {
			if g.Size() != c.Size() {
				t.Fatalf("size %d, native %d", g.Size(), c.Size())
			}
			// cgo represents C padding as fields named "_".
			i := 0
			for j := 0; j < c.NumField(); j++ {
				f := c.Field(j)
				if f.Name == "_" {
					continue
				}
				if i >= g.NumField() {
					t.Fatalf("missing field for %s", f.Name)
				}
				field := g.Field(i)
				if field.Offset != f.Offset || field.Type.Size() != f.Type.Size() {
					t.Errorf("%s offset %d size %d, native %s offset %d size %d", field.Name, field.Offset, field.Type.Size(), f.Name, f.Offset, f.Type.Size())
				}
				i++
			}
			if i != g.NumField() {
				t.Errorf("got %d Go fields and %d native fields", g.NumField(), i)
			}
		})
	}
	if integer(pq.IntArg(-42)) != -42 {
		t.Error("wrong integer union member")
	}
}
