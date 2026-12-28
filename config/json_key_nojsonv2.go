//go:build !goexperiment.jsonv2

package config

// nameJSONKey returns err as it is. The position of a value that a type's own
// method refused comes from encoding/json/v2, which a build with
// GOEXPERIMENT=nojsonv2 does not have.
func nameJSONKey(err error, _ []byte, _ any) error {
	return err
}
