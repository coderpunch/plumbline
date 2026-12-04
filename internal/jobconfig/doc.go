// Package jobconfig builds the input of one job: the keys config.json, env
// and redact of the job Secret (I-01, Spec 5.2.4, Spec 5.2.5), with the
// fixed keys of Spec 5.4.1, the merge order of Spec 5.4.2, the computed keys
// of Spec 6.7 and Spec 6.8, the placement of the job token and of the
// preset token (Spec 5.5, Spec 5.5.8) and the job layers of Spec 9.5. It
// also builds the check configuration and the pool checksum of
// Spec 5.16.2.
//
// It replaces the child-process runner of the prototype (Spec 2.8.3): the
// env key holds only names of the I-01 allowlist, not a scrubbed copy of a
// server environment. MergeHostRules and staticHostRules are the two kept
// functions of prototype:internal/runner.
package jobconfig
