package ocp

import (
	"context"
	"fmt"
)

// SignIn asks for one PV (Settings > Sources > Test): it proves the API
// server, the token (or the OAuth sign-in) and the right to list PVs.
func (c *Client) SignIn(ctx context.Context) (string, error) {
	n, err := c.pvCount(ctx)
	if err != nil {
		return "", err
	}
	if n < 0 {
		return "may list persistent volumes", nil
	}
	return fmt.Sprintf("may list persistent volumes (%d)", n), nil
}
