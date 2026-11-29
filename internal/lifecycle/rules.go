package lifecycle

import (
	"fmt"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
)

// ruleResolver gives the two run values of repositoryRules that the start
// needs: the size class and jobTimeoutMinutes (Spec 9.2, Spec 5.6.3). For
// each field, the rule that wins among the rules that match and set the
// field gives the value: exact rules win over glob rules; within the same
// kind, higher precedence wins, then the later rule in the file.
//
// Design choice: rules.Resolver resolves only the fields of App Sync and the
// schedulers; this resolver uses the same order and the same match lists.
type ruleResolver struct {
	rules []compiledRule
}

type compiledRule struct {
	index int
	exact bool
	rule  config.RepositoryRule
	list  *rules.List
}

func newRuleResolver(rs []config.RepositoryRule) (*ruleResolver, error) {
	r := &ruleResolver{}
	for i, rule := range rs {
		l, err := rules.Compile(rule.Match)
		if err != nil {
			return nil, fmt.Errorf("lifecycle: repositoryRules[%d].match: %w", i, err)
		}
		r.rules = append(r.rules, compiledRule{index: i, exact: rule.IsExact(), rule: rule, list: l})
	}
	return r, nil
}

func (a compiledRule) beats(b compiledRule) bool {
	if a.exact != b.exact {
		return a.exact
	}
	if a.rule.Precedence != b.rule.Precedence {
		return a.rule.Precedence > b.rule.Precedence
	}
	return a.index > b.index
}

// runValues returns the effective size class and jobTimeoutMinutes of the
// repository in the pool: the winning rule, else the pool value (which
// holds the limits.* value after the load, Spec 9.2).
func (r *ruleResolver) runValues(p config.Pool, defaultClass, repo string) (class string, timeoutMinutes int) {
	class, timeoutMinutes = p.Class, p.JobTimeoutMinutes
	if class == "" {
		class = defaultClass
	}
	var cl, to *compiledRule
	for i := range r.rules {
		c := &r.rules[i]
		if !c.list.Match(repo) {
			continue
		}
		if c.rule.Class != "" && (cl == nil || c.beats(*cl)) {
			cl = c
		}
		if c.rule.JobTimeoutMinutes != nil && (to == nil || c.beats(*to)) {
			to = c
		}
	}
	if cl != nil {
		class = cl.rule.Class
	}
	if to != nil {
		timeoutMinutes = *to.rule.JobTimeoutMinutes
	}
	return class, timeoutMinutes
}
