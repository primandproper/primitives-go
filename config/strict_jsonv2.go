//go:build goexperiment.jsonv2

package config

import (
	jsonv2 "encoding/json/v2"
	"reflect"
)

// encoding/json calls UnmarshalJSONFrom only when it is built on encoding/json/v2,
// which is the default. A build with GOEXPERIMENT=nojsonv2 has no such package to
// import, and nothing that would call the method.
func init() {
	jsonFormat.selfDecoders = append(jsonFormat.selfDecoders, reflect.TypeFor[jsonv2.UnmarshalerFrom]())
}
