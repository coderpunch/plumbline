package auth

// Need is the grant that one operation needs (Spec 8.4 "Permission
// matrix").
type Need struct {
	Public   bool    // no credential: the API switch and the network policy only
	System   bool    // the system grant
	AnyOf    []Scope // one scope is sufficient (EE-171), on the named org or repo
	Filtered bool    // a list operation: the list filter of Spec 8.4 (U-34, U-53)
}

var (
	repoReadOrOrgWrite  = []Scope{ScopeRepoRead, ScopeOrgWrite}
	repoWriteOrOrgWrite = []Scope{ScopeRepoWrite, ScopeOrgWrite}
	orgWrite            = []Scope{ScopeOrgWrite}
	orgRead             = []Scope{ScopeOrgRead}
)

// matrix is the permission matrix of Spec 8.4, keyed by "METHOD template"
// with the path templates of the OpenAPI files. It names every EE operation
// (also the five package operations of M5) and every operation of
// /plumbline/v1 of Spec 7.4.
var matrix = map[string]Need{
	"GET /metrics":                          {Public: true},
	"POST /system/v1/sync":                  {System: true},
	"POST /system/v1/jobs/purge":            {System: true},
	"POST /system/v1/jobs/add":              {System: true},
	"POST /system/v1beta1/packages/graphql": {System: true},
	"POST /system/v1beta1/packages/{datasource}/{packageName}/jobs": {System: true},
	"GET /system/v1/status":                                                   {System: true},
	"GET /system/v1/tasks/queue":                                              {System: true},
	"GET /system/v1/jobs/queue":                                               {System: true},
	"GET /system/v1/jobs/logs/{jobId}":                                        {System: true},
	"GET /system/v1/queues":                                                   {System: true},
	"POST /system/v1/queues":                                                  {System: true},
	"PATCH /system/v1/queues/{queueName}":                                     {System: true},
	"DELETE /system/v1/queues/{queueName}":                                    {System: true},
	"PATCH /system/v1/orgs/{org}/queue":                                       {System: true},
	"DELETE /system/v1/orgs/{org}/queue":                                      {System: true},
	"PATCH /system/v1/repos/{orgRepo}/queue":                                  {System: true},
	"DELETE /system/v1/repos/{orgRepo}/queue":                                 {System: true},
	"POST /api/v1/repos/{orgRepo}/-/jobs/run":                                 {AnyOf: repoWriteOrOrgWrite},
	"GET /api/v1/repos/{orgRepo}/-/jobs/{jobId}":                              {AnyOf: repoReadOrOrgWrite},
	"GET /api/v1/repos/{orgRepo}/-/jobs":                                      {AnyOf: repoReadOrOrgWrite},
	"GET /api/v1/orgs/-/libyears":                                             {AnyOf: orgWrite, Filtered: true},
	"POST /api/v1beta1/orgs/{org}/-/packages/graphql":                         {AnyOf: orgWrite},
	"POST /api/v1beta1/repos/{orgRepo}/-/packages/graphql":                    {AnyOf: []Scope{ScopeRepoWrite}},
	"POST /api/v1beta1/orgs/{org}/-/packages/{datasource}/{packageName}/jobs": {AnyOf: orgWrite},
	"GET /api/v1/orgs/{org}/-/libyears":                                       {AnyOf: orgWrite},
	"GET /api/v1/orgs/-/rate-limit":                                           {AnyOf: orgRead, Filtered: true},
	"GET /api/v1/orgs/{org}/-/rate-limit":                                     {AnyOf: orgRead},
	"GET /api/v1/repos/{orgRepo}/-/libyears":                                  {AnyOf: repoReadOrOrgWrite},
	"GET /api/v1/orgs":                                                        {AnyOf: orgWrite, Filtered: true},
	"GET /api/v1/orgs/{org}/-/repos":                                          {AnyOf: repoReadOrOrgWrite, Filtered: true},
	"GET /api/v1/orgs/{org}":                                                  {AnyOf: orgWrite},
	"GET /api/v1/repos/{orgRepo}/-/pulls":                                     {AnyOf: repoReadOrOrgWrite},
	"GET /api/v1/repos/{orgRepo}":                                             {AnyOf: repoReadOrOrgWrite},
	"GET /api/v1/repos/{orgRepo}/-/dashboard":                                 {AnyOf: repoReadOrOrgWrite},
	"GET /plumbline/v1/openapi.yaml":                                          {Public: true},
	"GET /plumbline/v1/jobs/{jobId}":                                          {AnyOf: repoReadOrOrgWrite},
	"POST /plumbline/v1/jobs/{jobId}/cancel":                                  {AnyOf: repoWriteOrOrgWrite},
	"GET /plumbline/v1/jobs/{jobId}/log/stream":                               {AnyOf: repoReadOrOrgWrite},
	"GET /plumbline/v1/repos/{orgRepo}/-/post-run":                            {AnyOf: repoReadOrOrgWrite},
	"GET /plumbline/v1/pools":                                                 {System: true},
	"GET /plumbline/v1/depot/stats":                                           {System: true},
	"POST /plumbline/v1/depot/purge":                                          {System: true},
	"POST /plumbline/v1/depot/kv/purge":                                       {System: true},
	"POST /plumbline/v1/repos/{orgRepo}/-/repo-cache/rollback":                {System: true},
	"DELETE /plumbline/v1/repos/{orgRepo}/-/repo-cache":                       {System: true},
	"GET /plumbline/v1/api-keys":                                              {System: true},
	"POST /plumbline/v1/api-keys":                                             {System: true},
	"DELETE /plumbline/v1/api-keys/{id}":                                      {System: true},
	"GET /plumbline/v1/audit":                                                 {System: true},
}

// Permission returns the grant of the operation with method and path
// template (Spec 8.4 "Permission matrix"). An operation that the table does
// not name needs System, so an operation without a row fails closed
// (Spec 8.4). known is false for such an operation.
func Permission(method, template string) (n Need, known bool) {
	n, known = matrix[method+" "+template]
	if !known {
		return Need{System: true}, false
	}
	return n, true
}
