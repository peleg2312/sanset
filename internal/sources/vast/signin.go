package vast

import "context"

// SignIn finds the VMS API and signs in (Settings > Sources > Test): one
// sign-in and one clusters call with page_size=1.
func (c *Client) SignIn(ctx context.Context) (string, error) {
	if err := c.discover(ctx); err != nil {
		return "", err
	}
	return "VMS API at " + c.Base() + ", signed in with " + c.Mode(), nil
}
