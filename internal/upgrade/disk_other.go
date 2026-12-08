//go:build !unix

package upgrade

import "errors"

func diskFree(string) (int64, error) { return 0, errors.New("not supported") }
