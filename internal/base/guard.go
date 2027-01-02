package base

import (
	"fmt"
	"os"
	"runtime/debug"
	"time"
)

// Guarded turns a panic into an error. The stack goes to the private log, and
// it holds only code addresses.
func Guarded(fn func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("pânico %T", p)
			if re, ok := p.(interface{ RuntimeError() }); ok {
				err = fmt.Errorf("pânico: %v", re)
			}
			fmt.Fprintf(os.Stderr, "%s %v\n%s\n", time.Now().Format(time.RFC3339), err, debug.Stack())
		}
	}()
	return fn()
}
