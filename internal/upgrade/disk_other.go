//go:build !unix

package upgrade

import "errors"

func diskFree(string) (int64, error) { return 0, errors.New("not supported") }

func diskSpaceOS(string) (int64, int64, error) { return 0, 0, errors.New("not supported") }
