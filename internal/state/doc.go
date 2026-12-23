// Package state is the engine's database, state.db. It knows the tables and how to change
// them from one version to the next; the packages that use a table bring their own queries.
// See docs/design/engine.md, section 8.
package state
