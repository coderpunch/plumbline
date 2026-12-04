package lifecycle

import "github.com/coderpunch/plumbline/internal/config"

// runValues returns the effective size class and jobTimeoutMinutes of a
// job of repo in the pool p (Spec 9.2 repositoryRules, Spec 5.6.3), from the
// one rule resolver of internal/appsync/rules.
func (c *Controller) runValues(p config.Pool, repo string) (class string, timeoutMinutes int) {
	return c.rules.Resolve(repo).RunValues(p, c.o.Config.Limits.DefaultClass)
}
