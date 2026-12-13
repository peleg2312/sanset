package vcenter

import (
	"context"
	"strings"
)

// SignIn opens one session and closes it again: Settings > Sources > Test.
// It returns what vCenter says it is.
func (c *Client) SignIn(ctx context.Context) (string, error) {
	if _, _, err := c.session(ctx); err != nil {
		return "", err
	}
	a := c.About()
	c.Close(ctx)
	return strings.TrimSpace(a.FullName), nil
}
