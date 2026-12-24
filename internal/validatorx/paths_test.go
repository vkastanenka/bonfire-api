package validatorx

import "testing"

// requiredMsg is the default message emitted for failed required validations.
const requiredMsg = "This field is required."

// TestFieldNames verifies struct-tag precedence, comma-option stripping, and
// Go-name fallback when naming fields in validation errors.
func TestFieldNames(t *testing.T) {
	type names struct {
		A string `json:"aJSON" validate:"required"`
		B string `query:"bQuery" validate:"required"`
		C string `path:"cPath" validate:"required"`
		D string `json:"dJSON" query:"dQuery" path:"dPath" validate:"required"` // json beats query and path
		E string `query:"eQuery" path:"ePath" validate:"required"`              // query beats path
		F string `json:"fOpt,omitempty" validate:"required"`                    // options after the comma are dropped
		G string `json:",omitempty" query:"gQuery" validate:"required"`         // no json name, so query
		H string `json:"-" query:"hQuery" validate:"required"`                  // "-" is skipped
		I string `json:"-" validate:"required"`                                 // nothing usable, so the Go name
		J string `validate:"required"`                                          // no tag, so the Go name
	}

	expect(t, New(), &names{},
		viol{"aJSON", "REQUIRED", requiredMsg},
		viol{"bQuery", "REQUIRED", requiredMsg},
		viol{"cPath", "REQUIRED", requiredMsg},
		viol{"dJSON", "REQUIRED", requiredMsg},
		viol{"eQuery", "REQUIRED", requiredMsg},
		viol{"fOpt", "REQUIRED", requiredMsg},
		viol{"gQuery", "REQUIRED", requiredMsg},
		viol{"hQuery", "REQUIRED", requiredMsg},
		viol{"I", "REQUIRED", requiredMsg},
		viol{"J", "REQUIRED", requiredMsg},
	)
}

// TestFieldPaths verifies full error paths across nested structs, pointers,
// slices, maps, generic roots, and non-pointer required checks, with the root
// type name stripped.
func TestFieldPaths(t *testing.T) {
	v := New()

	type inner struct {
		Name string `json:"name" validate:"required"`
	}
	type outer struct {
		Profile inner            `json:"profile"`
		Ptr     *inner           `json:"ptr"`
		Items   []*inner         `json:"items" validate:"dive"`
		ByKey   map[string]inner `json:"byKey" validate:"dive"`
	}

	t.Run("nested struct, pointer, slice index, and map key", func(t *testing.T) {
		in := outer{
			Ptr:   &inner{},
			Items: []*inner{{Name: "ok"}, {}},
			ByKey: map[string]inner{"k": {}},
		}

		// The same result whether the root is a pointer or a value.
		for name, root := range map[string]any{"pointer root": &in, "value root": in} {
			t.Run(name, func(t *testing.T) {
				expect(t, v, root,
					viol{"profile.name", "REQUIRED", requiredMsg},
					viol{"ptr.name", "REQUIRED", requiredMsg},
					viol{"items[1].name", "REQUIRED", requiredMsg},
					viol{"byKey[k].name", "REQUIRED", requiredMsg},
				)
			})
		}
	})

	t.Run("anonymous root", func(t *testing.T) {
		expect(t, v, &struct {
			A string `json:"a" validate:"required"`
		}{}, viol{"a", "REQUIRED", requiredMsg})
	})

	t.Run("generic root", func(t *testing.T) {
		expect(t, v, &paged[int]{Item: 1},
			viol{"limit", "MIN_VALUE", "Must be 1 or greater."})
	})

	t.Run("required on a non-pointer struct checks for the zero value", func(t *testing.T) {
		type cfg struct{ X string }
		expect(t, v, &struct {
			Cfg cfg `json:"cfg" validate:"required"`
		}{}, viol{"cfg", "REQUIRED", requiredMsg})
		expect(t, v, &struct {
			Cfg cfg `json:"cfg" validate:"required"`
		}{Cfg: cfg{X: "set"}})
	})
}

// TestEmbeddedStructPath documents a known limitation: encoding/json flattens
// embedded structs, whereas validation paths retain the embedded type name.
func TestEmbeddedStructPath(t *testing.T) {
	type Base struct {
		ID string `json:"id" validate:"required"`
	}
	type req struct {
		Base
	}
	expect(t, New(), &req{}, viol{"Base.id", "REQUIRED", requiredMsg})
}
