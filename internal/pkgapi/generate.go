package pkgapi

// The generate step of the GraphQL code (Spec 7.7, Spec 11.10.3): gqlgen
// writes the two exec packages from the MIT SDL copies, then tools/gqlnotice
// puts the source notice first in each generated file. The CI drift check
// runs this whole step and compares the result with the committed files.
//go:generate go tool gqlgen generate --config schema/gqlgen.packages.yml
//go:generate go tool gqlgen generate --config schema/gqlgen.repository.yml
//go:generate go run ../../tools/gqlnotice packagesgql=packages.graphql repositorygql=repository-packages.graphql
