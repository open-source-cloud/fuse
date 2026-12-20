package packages

import "errors"

var (
	// ErrLoadedPackageNotFound is returned when the loaded package is not found
	ErrLoadedPackageNotFound = errors.New("loaded package not found")
	// ErrLoadedFunctionNotFound is returned when the loaded function is not found
	ErrLoadedFunctionNotFound = errors.New("loaded function not found")
)

// ErrReservedPackageID is returned when a package registration uses the namespace of the
// built-in packages.
var ErrReservedPackageID = errors.New("package id is reserved for built-in packages")
