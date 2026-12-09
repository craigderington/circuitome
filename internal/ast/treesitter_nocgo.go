//go:build !cgo

package ast

import "errors"

// ErrCGODisabled is returned when Tree-sitter analyzers are invoked in a !cgo build.
var ErrCGODisabled = errors.New("tree-sitter analyzer requires CGO_ENABLED=1")

func defaultExtraAnalyzers() []LanguageAnalyzer {
	return nil
}

// CAnalyzer is a !cgo stub for the C Tree-sitter analyzer.
type CAnalyzer struct{}

// NewCAnalyzer returns a stub C analyzer in !cgo builds.
func NewCAnalyzer() *CAnalyzer {
	return &CAnalyzer{}
}

// Extensions returns the file extensions associated with C source/headers.
func (a *CAnalyzer) Extensions() []string {
	return []string{".c", ".h"}
}

// ParseFile returns ErrCGODisabled in !cgo builds.
func (a *CAnalyzer) ParseFile(filePath string, src []byte) (*FileSymbols, error) {
	return nil, ErrCGODisabled
}

// TSAnalyzer is a !cgo stub for the TypeScript/TSX Tree-sitter analyzer.
type TSAnalyzer struct{}

// NewTSAnalyzer returns a stub TypeScript/TSX analyzer in !cgo builds.
func NewTSAnalyzer() *TSAnalyzer {
	return &TSAnalyzer{}
}

// Extensions returns the file extensions associated with TypeScript/TSX source files.
func (a *TSAnalyzer) Extensions() []string {
	return []string{".ts", ".tsx"}
}

// ParseFile returns ErrCGODisabled in !cgo builds.
func (a *TSAnalyzer) ParseFile(filePath string, src []byte) (*FileSymbols, error) {
	return nil, ErrCGODisabled
}

// PythonAnalyzer is a !cgo stub for the Python Tree-sitter analyzer.
type PythonAnalyzer struct{}

// NewPythonAnalyzer returns a stub Python analyzer in !cgo builds.
func NewPythonAnalyzer() *PythonAnalyzer {
	return &PythonAnalyzer{}
}

// Extensions returns the file extensions associated with Python source files.
func (a *PythonAnalyzer) Extensions() []string {
	return []string{".py"}
}

// ParseFile returns ErrCGODisabled in !cgo builds.
func (a *PythonAnalyzer) ParseFile(filePath string, src []byte) (*FileSymbols, error) {
	return nil, ErrCGODisabled
}

// RustAnalyzer is a !cgo stub for the Rust Tree-sitter analyzer.
type RustAnalyzer struct{}

// NewRustAnalyzer returns a stub Rust analyzer in !cgo builds.
func NewRustAnalyzer() *RustAnalyzer {
	return &RustAnalyzer{}
}

// Extensions returns the file extensions associated with Rust source files.
func (a *RustAnalyzer) Extensions() []string {
	return []string{".rs"}
}

// ParseFile returns ErrCGODisabled in !cgo builds.
func (a *RustAnalyzer) ParseFile(filePath string, src []byte) (*FileSymbols, error) {
	return nil, ErrCGODisabled
}
