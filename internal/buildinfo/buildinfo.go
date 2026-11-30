// Package buildinfo хранит версию и метаданные сборки, подставляемые через -ldflags.
package buildinfo

var (
	// Version — версия из VERSION/тега.
	Version = "dev"
	// Commit — короткий SHA коммита.
	Commit = "none"
	// Date — дата сборки.
	Date = "unknown"
)
