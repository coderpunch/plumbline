package github

import (
	"context"

	"github.com/coderpunch/plumbline/internal/platform"
)

var _ platform.RateLimiter = (*Client)(nil)

// RateLimit calls GET /rate_limit with the controller's installation token
// of inst (Spec 4.1.2 table, Spec 6.7, EE-013). The body keeps the GitHub
// shape of resources and rate (platform.RateLimitSnapshot).
func (c *Client) RateLimit(ctx context.Context, inst platform.InstallationRef) (platform.RateLimitSnapshot, error) {
	token, err := c.installationToken(ctx, inst.ID)
	if err != nil {
		return platform.RateLimitSnapshot{}, err
	}
	var s platform.RateLimitSnapshot
	if _, err := c.getJSON(ctx, "/rate_limit", tokenAuth(token), &s); err != nil {
		return platform.RateLimitSnapshot{}, err
	}
	return s, nil
}
