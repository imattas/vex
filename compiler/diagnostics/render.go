// Package diagnostics provides stable text and JSON renderers for source diagnostics.
package diagnostics

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"vex/compiler/session"
	"vex/compiler/source"
)

type JSONDiagnostic struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	File     string `json:"file"`
	Start    int    `json:"start"`
	End      int    `json:"end"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Message  string `json:"message"`
}

func Text(w io.Writer, file *source.File, items []session.Diagnostic) error {
	return TextFiles(w, source.NewFileSet(file), items)
}

func TextFiles(w io.Writer, files *source.FileSet, items []session.Diagnostic) error {
	for _, d := range items {
		file := diagnosticFile(files, d.Span.File)
		if file == nil {
			return fmt.Errorf("no source file available for diagnostic %s", d.Code)
		}
		line, column := file.LineColumn(d.Span.Start)
		lineStart := d.Span.Start - (column - 1)
		lineEnd := lineStart
		for lineEnd < len(file.Text) && file.Text[lineEnd] != '\n' && file.Text[lineEnd] != '\r' {
			lineEnd++
		}
		lineText := string(file.Text[lineStart:lineEnd])
		width := d.Span.End - d.Span.Start
		if width < 1 {
			width = 1
		}
		if width > lineEnd-d.Span.Start {
			width = lineEnd - d.Span.Start
		}
		if width < 1 {
			width = 1
		}
		if _, err := fmt.Fprintf(w, "%s[%s]: %s\n --> %s:%d:%d\n %3d | %s\n     | %s%s %s\n", severity(d.Severity), d.Code, d.Message, file.Name, line, column, line, lineText, strings.Repeat(" ", column-1), strings.Repeat("^", width), d.Message); err != nil {
			return err
		}
	}
	return nil
}

func JSON(w io.Writer, file *source.File, items []session.Diagnostic) error {
	return JSONFiles(w, source.NewFileSet(file), items)
}

func JSONFiles(w io.Writer, files *source.FileSet, items []session.Diagnostic) error {
	out := make([]JSONDiagnostic, 0, len(items))
	for _, d := range items {
		file := diagnosticFile(files, d.Span.File)
		if file == nil {
			return fmt.Errorf("no source file available for diagnostic %s", d.Code)
		}
		line, column := file.LineColumn(d.Span.Start)
		out = append(out, JSONDiagnostic{Code: d.Code, Severity: severity(d.Severity), File: file.Name, Start: d.Span.Start, End: d.Span.End, Line: line, Column: column, Message: d.Message})
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

func severity(value session.Severity) string {
	if value == session.SeverityWarning {
		return string(value)
	}
	return string(session.SeverityError)
}

func diagnosticFile(files *source.FileSet, name string) *source.File {
	if name != "" {
		if file, ok := files.Get(name); ok {
			return file
		}
	}
	return files.First()
}
