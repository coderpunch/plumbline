package platform

// LinkBuilder builds the web URLs of the platform (Design choice: M3 Q-61,
// M4 Q-64). The ingest uses PullRequestLink for a pull request that the
// report names and that no webhook delivered yet (Spec 7.6 "Pull
// requests"). The Web UI uses the organization and repository links and
// the avatar images (Spec 8.6: "<web URL>/<login>.png on GitHub"). The
// GitHub adapter implements it with the web base URL of the platform.
type LinkBuilder interface {
	PullRequestLink(repoFullName string, number int) string
	// OrgLink is the web page of an organization.
	OrgLink(org string) string
	// RepoLink is the web page of a repository (<org>/<repo>).
	RepoLink(repoFullName string) string
	// AvatarURL is the avatar image of a user or an organization login.
	AvatarURL(login string) string
}
