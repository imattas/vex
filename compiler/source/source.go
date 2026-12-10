// Package source owns immutable source text and byte-based source spans.
package source

import (
	"sort"
)

type Span struct {
	Start int
	End   int
	// File identifies the source unit when a compilation includes several files.
	File string
}

type File struct {
	Name       string
	Text       []byte
	lineStarts []int
}

func New(name string, text []byte) *File {
	copyText := append([]byte(nil), text...)
	starts := []int{0}
	for i := 0; i < len(copyText); i++ {
		switch copyText[i] {
		case '\r':
			if i+1 < len(copyText) && copyText[i+1] == '\n' {
				i++
			}
			starts = append(starts, i+1)
		case '\n':
			starts = append(starts, i+1)
		}
	}
	return &File{Name: name, Text: copyText, lineStarts: starts}
}

func (f *File) Span(start, end int) Span {
	return Span{Start: start, End: end, File: f.Name}
}

type FileSet struct {
	files map[string]*File
	first *File
}

func NewFileSet(files ...*File) *FileSet {
	set := &FileSet{files: make(map[string]*File, len(files))}
	for _, file := range files {
		set.Add(file)
	}
	return set
}

func (s *FileSet) Add(file *File) {
	if s == nil || file == nil {
		return
	}
	if s.files == nil {
		s.files = make(map[string]*File)
	}
	if s.first == nil {
		s.first = file
	}
	s.files[file.Name] = file
}

func (s *FileSet) Get(name string) (*File, bool) {
	if s == nil {
		return nil, false
	}
	file, ok := s.files[name]
	return file, ok
}

func (s *FileSet) Files() []*File {
	if s == nil {
		return nil
	}
	files := make([]*File, 0, len(s.files))
	for _, file := range s.files {
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	return files
}

func (s *FileSet) First() *File {
	if s == nil {
		return nil
	}
	return s.first
}

// LineColumn returns one-based line and byte-column coordinates for an offset.
func (f *File) LineColumn(offset int) (line, column int) {
	if offset < 0 {
		offset = 0
	}
	if offset > len(f.Text) {
		offset = len(f.Text)
	}
	i := sort.Search(len(f.lineStarts), func(i int) bool { return f.lineStarts[i] > offset }) - 1
	return i + 1, offset - f.lineStarts[i] + 1
}
