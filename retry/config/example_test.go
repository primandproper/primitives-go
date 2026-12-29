package retrycfg_test

import (
	"context"
	"fmt"
	"time"

	"github.com/primandproper/primitives-go/v3/config"
	retrycfg "github.com/primandproper/primitives-go/v3/retry/config"
)

func ExampleNewExponentialBackoffPolicy() {
	policy, err := retrycfg.NewExponentialBackoffPolicy(retrycfg.Config{
		MaxAttempts:  3,
		InitialDelay: config.Duration(10 * time.Millisecond),
		MaxDelay:     config.Duration(100 * time.Millisecond),
		Multiplier:   2.0,
	}, retrycfg.WithName("example"))
	if err != nil {
		panic(err)
	}

	attempts := 0
	err = policy.Execute(context.Background(), func(_ context.Context) error {
		attempts++
		if attempts < 3 {
			return fmt.Errorf("not yet")
		}
		return nil
	})

	fmt.Println(err)
	fmt.Println(attempts)
	// Output:
	// <nil>
	// 3
}
