//go:build !darwin

package runner

import (
	"errors"
	"os"
)

func cloneFile(*os.File, *os.Root, string) error { return errors.ErrUnsupported }
