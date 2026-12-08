package platform

// LinkBuilder builds the web URL of a pull request of the platform (Design
// choice: M3 Q-61). The ingest uses it for a pull request that the report
// names and that no webhook delivered yet (Spec 7.6 "Pull requests"). The
// GitHub adapter implements it with the web base URL of the platform.
type LinkBuilder interface {
	PullRequestLink(repoFullName string, number int) string
}
