package routing

import (
	"math/big"
	"net"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/shoenig/test"
)

func Test_setScalar_rejectsOverflow(T *testing.T) {
	T.Parallel()

	// Parsing wide and narrowing via SetInt wraps silently: ?count=300 into an
	// int8 bound to 44, and the handler saw a plausible number instead of the
	// 400 the request had earned.
	T.Run("int8", func(t *testing.T) {
		t.Parallel()

		var v int8
		test.Error(t, setScalar(reflect.ValueOf(&v).Elem(), "300"))
		test.EqOp(t, int8(0), v)
	})

	T.Run("uint8", func(t *testing.T) {
		t.Parallel()

		var v uint8
		test.Error(t, setScalar(reflect.ValueOf(&v).Elem(), "300"))
	})

	T.Run("int16", func(t *testing.T) {
		t.Parallel()

		var v int16
		test.Error(t, setScalar(reflect.ValueOf(&v).Elem(), "40000"))
	})

	T.Run("still accepts an in-range value", func(t *testing.T) {
		t.Parallel()

		var v int8
		test.NoError(t, setScalar(reflect.ValueOf(&v).Elem(), "100"))
		test.EqOp(t, int8(100), v)
	})
}

type unbindableStruct struct{ A string }

type unexportedParams struct {
	Page int `query:"page"`
}

type unexportedScalar string

func TestNewBindPlan_ParamKinds(T *testing.T) {
	T.Parallel()

	register := func(name string, plan func(), wantPanic bool) {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			defer func() {
				test.EqOp(t, wantPanic, recover() != nil)
			}()

			plan()
		})
	}

	register("map", func() {
		newBindPlan[struct {
			V map[string]string `query:"v"`
		}](nil, http.MethodGet)
	}, true)
	register("struct", func() {
		newBindPlan[struct {
			V unbindableStruct `cookie:"v"`
		}](nil, http.MethodGet)
	}, true)
	register("pointer to pointer", func() {
		newBindPlan[struct {
			V **int `query:"v"`
		}](nil, http.MethodGet)
	}, true)
	register("header slice", func() {
		newBindPlan[struct {
			V []string `header:"V"`
		}](nil, http.MethodGet)
	}, true)
	register("nested slice", func() {
		newBindPlan[struct {
			V [][]string `query:"v"`
		}](nil, http.MethodGet)
	}, true)
	register("byte slice", func() {
		newBindPlan[struct {
			V []byte `query:"v"`
		}](nil, http.MethodGet)
	}, true)
	register("behind an unexported embedded pointer", func() {
		newBindPlan[struct{ *unexportedParams }](nil, http.MethodGet)
	}, true)
	register("unexported embedded scalar", func() {
		newBindPlan[struct {
			unexportedScalar `header:"V"`
		}](nil, http.MethodGet)
	}, true)
	register("host header", func() {
		newBindPlan[struct {
			V string `header:"host"`
		}](nil, http.MethodGet)
	}, true)

	register("behind an unexported embedded struct", func() {
		newBindPlan[struct{ unexportedParams }](nil, http.MethodGet)
	}, false)
	register("self-parsing struct in a header", func() {
		newBindPlan[struct {
			V time.Time `header:"V"`
		}](nil, http.MethodGet)
	}, false)
	register("self-parsing slice in a header", func() {
		newBindPlan[struct {
			V net.IP `header:"V"`
		}](nil, http.MethodGet)
	}, false)
	register("query parameter named Host", func() {
		newBindPlan[struct {
			V string `query:"Host"`
		}](nil, http.MethodGet)
	}, false)
	register("pointer to a slice", func() {
		newBindPlan[struct {
			V *[]string `query:"v"`
		}](nil, http.MethodGet)
	}, false)
}

func TestNewBindPlan_RequiredTag(T *testing.T) {
	T.Parallel()

	plan := newBindPlan[struct {
		ID        string `path:"id"         required:"false"`
		Untagged  string `query:"untagged"`
		True      string `query:"true"      required:"true"`
		One       string `header:"One"      required:"1"`
		False     string `cookie:"false"    required:"false"`
		Malformed string `query:"malformed" required:"yes"`
	}](nil, http.MethodGet)

	for name, want := range map[string]bool{
		"id":        true,
		"untagged":  false,
		"true":      true,
		"One":       true,
		"false":     false,
		"malformed": false,
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			for i := range plan.params {
				if plan.params[i].name == name {
					test.EqOp(t, want, plan.params[i].required)

					return
				}
			}

			t.Errorf("no parameter %q in the plan", name)
		})
	}
}

// Registration accepts a type on isScalarType's word, and the request is parsed
// by setScalar. A type only one of them accepts either fails every request or is
// refused for nothing.
func Test_isScalarType_agreesWithSetScalar(T *testing.T) {
	T.Parallel()

	// "1" parses as every supported kind.
	for _, typ := range []reflect.Type{
		reflect.TypeFor[string](), reflect.TypeFor[bool](),
		reflect.TypeFor[int](), reflect.TypeFor[int8](), reflect.TypeFor[int16](), reflect.TypeFor[int32](), reflect.TypeFor[int64](),
		reflect.TypeFor[uint](), reflect.TypeFor[uint8](), reflect.TypeFor[uint16](), reflect.TypeFor[uint32](), reflect.TypeFor[uint64](),
		reflect.TypeFor[uintptr](), reflect.TypeFor[float32](), reflect.TypeFor[float64](),
		reflect.TypeFor[complex64](), reflect.TypeFor[complex128](),
		reflect.TypeFor[*int](), reflect.TypeFor[**int](), reflect.TypeFor[big.Int](), reflect.TypeFor[*big.Int](),
		reflect.TypeFor[any](), reflect.TypeFor[textUnmarshaler](), reflect.TypeFor[unbindableStruct](),
		reflect.TypeFor[[]string](), reflect.TypeFor[[1]string](), reflect.TypeFor[map[string]string](),
		reflect.TypeFor[chan int](), reflect.TypeFor[func()](),
	} {
		T.Run(typ.String(), func(t *testing.T) {
			t.Parallel()

			err := setScalar(reflect.New(typ).Elem(), "1")
			test.EqOp(t, err == nil, isScalarType(typ))
		})
	}
}
