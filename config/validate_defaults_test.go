package config_test

import (
	"testing"

	circuitbreakingcfg "github.com/primandproper/primitives-go/v3/circuitbreaking/config"
	"github.com/primandproper/primitives-go/v3/config"
	"github.com/primandproper/primitives-go/v3/httpclient"
	retrycfg "github.com/primandproper/primitives-go/v3/retry/config"

	"github.com/shoenig/test"
)

// The documented flow is LoadFrom* followed by Validate, and neither applies
// defaults. These three configs used to fail it at their zero value, each on a
// field that only a defaulting step the flow never ran would have filled in.
func TestValidate_DefaultReliantConfigs(T *testing.T) {
	T.Parallel()

	for name, cfg := range map[string]any{
		"circuit breaker": &circuitbreakingcfg.Config{},
		"http client":     &httpclient.Config{},
		"retry":           &retrycfg.Config{},
	} {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			test.NoError(t, config.Validate(t.Context(), cfg))
		})
	}
}
