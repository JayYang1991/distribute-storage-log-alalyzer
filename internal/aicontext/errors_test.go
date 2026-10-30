package aicontext

import (
	"errors"
	"fmt"
	"testing"
)

func TestExceededClassification(t *testing.T) {
	for _, err := range []error{ErrExceeded, fmt.Errorf("remote: %w", ErrExceeded), errors.New("maximum context length exceeded")} {
		if !IsExceeded(err) {
			t.Fatal(err)
		}
	}
	for _, err := range []error{nil, errors.New("quota exhausted"), errors.New("context deadline exceeded")} {
		if IsExceeded(err) {
			t.Fatal(err)
		}
	}
}
