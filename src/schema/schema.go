//go:generate protoc --go_out=. --go_opt=paths=source_relative schema.proto

package schema

// This package contains bare protoc-generated code for our schema. It represents data at rest,
// as distinct from the semantic model used by the rest of the server. As such, it is only used
// directly in the [model] package.
