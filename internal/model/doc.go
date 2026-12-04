// Package model holds the closed value sets and the small value types that
// all Plumbline packages share.
//
// A closed set is a string type with one constant for each value and a
// Valid method. The strings are exactly the values of the CHECK lists of
// the schema (Spec 3.2.1: "A closed set of values is text with a CHECK
// list"). The test TestCheckListsMatchSpec compares each set with the DDL
// of Spec 3.2.
//
// The package has no I/O and imports no other Plumbline package. Every other
// package can import it.
package model
