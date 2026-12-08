package jobconfig

// BranchPrefix returns branchPrefix of the merged admin configuration of a
// job of the repository repo in the pool and the tenant: layers 1 to 4 of
// Spec 5.4.2 (the release defaults, the pool, the tenant and the matching
// repository rules, the strongest last). ok is false when no layer sets the
// key to a string, or the pool or the tenant is not in the configuration.
//
// The ingest uses it for rule 3 of Spec 7.6 "Branch prefix": "the merged
// admin value that the job configuration computes for the pool of
// job_attempt.pool, the tenant and the repository rules" (Spec 9.5; design
// decision, ADR-037). The remediate layers and the fixed keys do not count:
// they set no branchPrefix of a normal job.
func (b *Builder) BranchPrefix(pool, tenant, repo string) (prefix string, ok bool) {
	p, err := b.pool(pool)
	if err != nil {
		return "", false
	}
	t, err := b.tenant(tenant)
	if err != nil {
		return "", false
	}
	layers := []map[string]any{releaseDefaults(), p.RenovateConfig, t.RenovateConfig}
	for _, r := range b.rules.Matching(repo) {
		layers = append(layers, r.RenovateConfig)
	}
	prefix, ok = Merge(layers...)["branchPrefix"].(string)
	return prefix, ok
}
