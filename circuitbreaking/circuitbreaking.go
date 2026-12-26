package circuitbreaking

import (
	"github.com/primandproper/primitives-go/v3/errors"
)

// ErrCircuitBroken is returned when a circuit breaker has tripped.
var ErrCircuitBroken = errors.New("service circuit broken")

// CircuitBreaker tracks failures and successes to determine whether an operation should proceed.
//
// A caller the breaker lets through owes it exactly one Succeeded or Failed. Use
// Report to choose between them from an error.
type CircuitBreaker interface {
	Failed()
	Succeeded()
	CanProceed() bool
	CannotProceed() bool
}
