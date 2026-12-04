// Package poolcheck runs the configuration check job of each pool (Spec
// 5.16, ADR-025) inside the term of the controller leader: one
// renovate-config-validator run in a Kata Pod of the wrapper mode validate
// for the merged Renovate configuration of the pool. Its result, the table
// pool_check, decides the dispatch gate config-check (Spec 4.9.2).
//
// The package has two parts:
//
//   - Checksums, the pool checksums of Spec 5.16.2. They are computed one
//     time, at the start of the process, and the dispatcher reads them
//     (dispatch.Checksums).
//   - Runner, the check loop of one leader term: the start actions of Spec
//     5.16.3, the adoption of Spec 5.16.6, the create of the Secret and the
//     Pod (Spec 5.16.4), the status watch and the result of Spec 5.16.5, the
//     retries of Spec 5.16.6, the delete of both objects, and the gauge
//     plumbline_config_check_state (Spec 5.16.7). Each write runs behind the
//     fence of Spec 3.4.3.
package poolcheck
