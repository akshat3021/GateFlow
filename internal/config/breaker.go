package config

import (
	"errors"
	"fmt"
	"time"
)

// CircuitBreaker is opt-in for each named upstream. Missing means disabled.
type CircuitBreaker struct {
	FailureThreshold int      `json:"failure_threshold"`
	OpenTimeout      Duration `json:"open_timeout"`
}

func (b CircuitBreaker) validate(at string) error {
	errs := checkPositive(at, namedDuration{"open_timeout", b.OpenTimeout})
	errs = append(errs, checkRange(at+".failure_threshold", int64(b.FailureThreshold), 1, 1000))
	if okDuration(b.OpenTimeout) && (b.OpenTimeout.Duration < 100*time.Millisecond || b.OpenTimeout.Duration > time.Hour) {
		errs = append(errs, fmt.Errorf("%s.open_timeout: must be between 100ms and 1h", at))
	}
	return errors.Join(errs...)
}
