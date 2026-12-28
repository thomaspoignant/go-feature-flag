package flag_test

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
)

// maxStructTagLength is the longest struct tag TinyGo accepts. The WASM module is built with TinyGo, so a longer
// tag compiles with the standard Go toolchain and every test passes, but the WASM build fails.
const maxStructTagLength = 255

func TestStructTagsFitTinyGoLimit(t *testing.T) {
	types := []reflect.Type{
		reflect.TypeFor[flag.FlagDependency](),
		reflect.TypeFor[flag.InternalFlag](),
		reflect.TypeFor[flag.Rule](),
	}
	for _, typ := range types {
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			t.Run(typ.Name()+"."+field.Name, func(t *testing.T) {
				assert.LessOrEqual(t, len(field.Tag), maxStructTagLength,
					"the struct tag is too long for TinyGo (WASM build)")
			})
		}
	}
}
