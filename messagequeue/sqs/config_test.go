package sqs

import (
	"testing"
	"time"

	"github.com/primandproper/primitives-go/v3/config"

	"github.com/shoenig/test"
)

func TestConfig_WithDefaults(T *testing.T) {
	T.Parallel()

	T.Run("defaults only what is unset", func(t *testing.T) {
		t.Parallel()

		test.EqOp(t, Config{MaxMessages: DefaultMaxMessages}, Config{}.WithDefaults())

		set := Config{MaxMessages: 3, VisibilityTimeout: config.Duration(time.Minute), DisableHeartbeat: true}
		test.EqOp(t, set, set.WithDefaults())
	})
}

func TestConfig_ValidateWithContext(T *testing.T) {
	T.Parallel()

	cases := map[string]struct {
		cfg   Config
		valid bool
	}{
		"zero":                             {valid: true},
		"one message":                      {cfg: Config{MaxMessages: 1}, valid: true},
		"ten messages":                     {cfg: Config{MaxMessages: 10}, valid: true},
		"eleven messages":                  {cfg: Config{MaxMessages: 11}},
		"negative messages":                {cfg: Config{MaxMessages: -1}},
		"one second":                       {cfg: Config{VisibilityTimeout: config.Duration(time.Second)}, valid: true},
		"twelve hours":                     {cfg: Config{VisibilityTimeout: config.Duration(12 * time.Hour)}, valid: true},
		"more than twelve hours":           {cfg: Config{VisibilityTimeout: config.Duration(12*time.Hour + time.Second)}},
		"negative visibility":              {cfg: Config{VisibilityTimeout: config.Duration(-time.Second)}},
		"a fraction of a second":           {cfg: Config{VisibilityTimeout: config.Duration(500 * time.Millisecond)}},
		"seconds and a fraction of second": {cfg: Config{VisibilityTimeout: config.Duration(1500 * time.Millisecond)}},
	}

	for name, tc := range cases {
		T.Run(name, func(t *testing.T) {
			t.Parallel()

			err := tc.cfg.ValidateWithContext(t.Context())
			if tc.valid {
				test.NoError(t, err)
			} else {
				test.Error(t, err)
			}
		})
	}
}
