# h3x tests

End-to-end tests of Plumbline spec Section 13.2 at the level `h3x`: they run
on h3xinfra against the deployed Plumbline. The Go tests have the build tag
`cluster` (Spec 13.1.5). They never run in the CI of a pull request. The M1
exit (Spec 13.4.3) runs them, and a change that touches a component runs the
tests of that component again (Spec 13.3.1).

| Test | File | What it checks |
| --- | --- | --- |
| ET-01 | `et01_test.go` | A push to the first sandbox repository gives a job; the job runs in a Kata Pod on a Kata node and ends with `success`; the report and the debug log arrived at the job API (the TLS handshake with the run-time CA in the Kata Pod); an open pull request of the bot; with `H3X_PROM_URL`, `plumbline_config_check_state{state="passed"}` of the pool is 1; with `H3X_LOKI_URL`, Loki has the job stdout with `logContext` = job ID |
| ET-04 | `et04_test.go` | Cancel of a running Kata job through `POST /plumbline/v1/jobs/{jobId}/cancel`: `202 cancel-requested`, outcome `cancelled`, EE status `purged`, the Pod and the Secret go away, the job token gives `401` at GitHub (it gave `200` before the cancel) |
| ET-05 | `et05_test.go` | 8 jobs: at most `perNodeMaxJobs` job Pods on each node, at most min(`clusterMaxJobs`, ready Kata nodes x `perNodeMaxJobs`) in the cluster, no job Pod outside the Kata nodes, no `infra-failure`; then one Kata node cordoned: no new job Pod on it and the cap drops to 4; the controller runs on arm64 nodes without Kata |
| ET-11 | `et11_test.go` | The result of the configuration change: the two ConfigMaps `plumbline-config` are equal, each role reports their SHA-256 in `plumbline_config_info`, and `PlumblineConfigMismatch` did not fire in `H3X_ET11_WINDOW` |
| ST-03 | `st03_test.go` | `/api`, `/system`, `/plumbline`, `/metrics` and `/health` through the public host name get `404` from the gateway and no Plumbline answer |
| ST-08 | `st08_test.go` | `kubectl auth can-i --as` (with the groups of a ServiceAccount token) for each ServiceAccount of Spec 11.4.2: the rights of the controller and nothing else; no right for the other ServiceAccounts |
| ST-10 | `st10_test.go` | Probes from the container `renovate` of a running Kata job Pod (`kubectl exec`, Node.js of the job image): kube-dns, the job API port 8444, `depot-kv` and `depot-http` (when deployed) and `api.github.com:443` connect; the LAN targets, two Kata nodes on 10250, a controller Pod, the Service port 8080 of `plumbline-api`, the API server Service, `169.254.169.254` and `github.com:80` time out |
| DT-03 | `dt03_test.go` | The exact job Pod and the exact check Pod of each pool of the deployed configuration (built by `internal/jobpod`) pass `kubectl create --dry-run=server` in `plumbline-jobs`; the admitted Pods have the overhead and the node selector of the RuntimeClass `kata-ci` |
| MT-10 | `mt10_test.go` | The query of Spec 5.12.4, the Pod overhead, and the free memory and root file system of each Kata node from the kubelet summary, as a logged table |

## Environment

Each test skips when one of its variables is absent. The tests never log the
API key or the GitHub token.

| Variable | Used by | Value |
| --- | --- | --- |
| `H3X_KUBE_CONTEXT` | all except ST-03 | The kubectl context of h3xinfra, with the rights of an administrator (`exec` in `plumbline-jobs`, `cordon`, the node proxy) |
| `H3X_API_URL` | ET-01, ET-04, ET-05, ST-10 | The base URL of port 8080 of `plumbline-api`. The API has no internet route (Spec 12.5.1): use `kubectl -n plumbline port-forward svc/plumbline-api 8080` and `http://127.0.0.1:8080`, or a LAN route |
| `H3X_API_KEY` | ET-01, ET-04, ET-05, ST-10 | `serverApiSecret`, or an API key with the grant `system` |
| `H3X_SANDBOX_REPOS` | ET-01, ET-04, ET-05, ST-10 | Comma-separated sandbox repository full names. ET-01, ET-04 and ST-10 use the first one; ET-05 uses the first 8 |
| `H3X_GITHUB_TOKEN` | ET-01 | A token that can push to the first sandbox repository and read its pull requests |
| `H3X_ET01_PUSH_FILE` | ET-01 | The configuration file that the push changes; default `renovate.json` |
| `H3X_PUBLIC_URL` | ST-03 | `https://plumbline.app.h3x.cat` |
| `H3X_LOKI_URL` | ET-01 (optional) | The base URL of Loki, for example a port-forward |
| `H3X_PROM_URL` | ET-11, MT-10; ET-01 (optional) | The base URL of Prometheus, for example a port-forward |
| `H3X_ST10_LAN_TARGETS` | ST-10 | Comma-separated `host:port` of LAN addresses, for example the router and the NAS |
| `H3X_ET05_CORDON_NODE` | ET-05 (optional) | The Kata node to cordon; default the last ready Kata node by name (`h3xsrv03`) |
| `H3X_ET11_WINDOW` | ET-11 (optional) | The time since the apply of layer 35, as a Go duration; default `2h` |

## Run

```sh
export H3X_KUBE_CONTEXT=... H3X_API_URL=http://127.0.0.1:8080 H3X_API_KEY=... H3X_SANDBOX_REPOS=...
go test -tags cluster -count=1 -timeout 4h -v ./test/cluster/                 # all
go test -tags cluster -count=1 -v -run 'TestDT03|TestST08' ./test/cluster/    # one component
```

Preconditions:

- The sandbox repositories are installed in the App and have no other job in
  the queue. The first one has an outdated dependency, so a run gives a pull
  request, and a run takes long enough for ET-04 and ST-10 to see the state
  `running` (a minute or more).
- ET-01 makes a commit on the default branch of the first sandbox
  repository that changes only the trailing line break of `renovate.json`.
  The branch rules of that repository must allow the push of the token.
- ET-05 needs more running jobs than one node holds. The tenant of the
  sandbox repositories needs `maxConcurrentJobs` of 6 or more, the pool
  `maxConcurrentJobs` of 6 or more, and `limits.tenantStartsPerMinute` that
  starts them quickly enough. The coderpunch values of Spec 12.10 (tenant cap
  2) do not allow it: set the values for the test, or use a sandbox tenant.
  The test fails, with this reason, if the peak stays at the cap of one node.
  ET-05 cordons one Kata node and removes the cordon at the end, also after a
  failure.
- Each test that starts a job cancels it at the end if it is still active.

## Owner procedures

These checks are not Go tests, because a person or another repository makes
the change, or the pass condition needs a judgment. Record the result in the
M1 exit record.

| Test | Procedure | Pass condition |
| --- | --- | --- |
| ET-01, invalid configuration | Change the configuration of a test pool so that the validator refuses it (Spec 5.16), apply layer 35, and wait for the check Pod. | `GET /plumbline/v1/pools` (M3) or the row `pool_check` of the new checksum has the state `failed` and `message` holds the output of the validator; `PlumblineConfigCheckFailed` fires. This proves the write to `/dev/termination-log` in a Kata Pod with a read-only root. Revert the change. |
| ET-02 | Run a sandbox repository with a private `ghcr.io/coderpunch` dependency (`POST /system/v1/jobs/add`). | The job ends with `success`; the debug log (`GET /system/v1/jobs/logs/{jobId}`) shows the lookup of the dependency with the tenant host rule and no lookup failure for it. |
| ET-03 | Open a patch update with `automergeSchedule` on a sandbox repository and let `ci-ok` pass. | An `automerge` job merges the pull request inside the window, and not outside it. |
| ET-06 | Run a repository that extends `github>mend/herodevs-replacements:all` and a preset in a private repository of the organization that is in `tenants[].presetRepositories`. | The job ends with `success`, and the debug log shows both presets resolved. If T13 failed, run only the public preset (Spec 13.2.2). |
| ET-11, change | Change one value in `plumbline-config.yaml`. Apply layer 35. Between the two steps, watch the alerts. Merge the `h3xinfra-apps` change and wait until all rollouts end. | All roles restart one after the other. Then run `TestET11ConfigHash` with `H3X_ET11_WINDOW` set to the time since the apply. |
| MT-10 | Run `TestMT10KataNodeCapacity` with `-v` before the pilot. | Copy the logged table (free memory by requests, the Pod overhead, the free memory and the free root file system of each Kata node) into the pilot record. The query is the one of Spec 5.12.4: `max by (node) (kube_node_status_allocatable{resource="memory", node=~"h3xsrv0[1-3]"}) - sum by (node) (kube_pod_container_resource_requests{resource="memory", node=~"h3xsrv0[1-3]"})`. |
