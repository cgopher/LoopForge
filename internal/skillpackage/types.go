// Package skillpackage inspects and imports complete, untrusted skill directory
// trees from in-memory ZIP archives or public GitHub repositories. It never
// extracts files to disk, installs dependencies, or executes package contents.
package skillpackage

import "fmt"

// Request identifies a public GitHub repository and optionally a ref and skill
// directory. Path is repository-relative; "." explicitly selects its root.
// For a tree/blob URL whose ref contains '/', Ref must disambiguate that ref.
// Use the canonical repository URL to override a URL's ref, or to re-import a
// preview pinned to Source.Commit with the selected Candidate.Path.
type Request struct {
	URL  string `json:"url"`
	Ref  string `json:"ref,omitempty"`
	Path string `json:"path,omitempty"`
}

// Source records provenance. GitHub sources retain a canonical repository URL,
// the requested ref, and its resolved immutable commit. Path is the selected
// directory after removing one archive wrapper; it is empty for an unselected
// multi-candidate preview, and "." for the root.
type Source struct {
	Kind     string `json:"kind"`
	URL      string `json:"url,omitempty"`
	Ref      string `json:"ref,omitempty"`
	Commit   string `json:"commit,omitempty"`
	Path     string `json:"path,omitempty"`
	Filename string `json:"filename,omitempty"`
}

// File is an inert, complete file relative to the selected skill directory.
// Mode contains only Unix permission bits, including executable bits.
type File struct {
	Path    string
	Content []byte
	Mode    uint32
}

// FileInfo describes one file without returning its contents.
type FileInfo struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Mode uint32 `json:"mode,omitempty"`
}

// Candidate describes a directory containing a valid SKILL.md. Files and byte
// counts include its entire subtree, not just the instruction document.
// SuggestedID is a nonempty ASCII suggestion of at most 64 bytes; callers must
// still handle catalog ID conflicts themselves.
type Candidate struct {
	Path        string     `json:"path"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	SuggestedID string     `json:"suggestedId"`
	FileCount   int        `json:"fileCount"`
	TotalBytes  int64      `json:"totalBytes"`
	Files       []FileInfo `json:"files"`
}

// Preview lists available skill directories without installing anything.
type Preview struct {
	Source     Source      `json:"source"`
	Candidates []Candidate `json:"candidates"`
}

// Package contains exactly one selected skill directory, ready for the caller
// to persist atomically. Importing it does not itself perform any writes.
type Package struct {
	Candidate Candidate
	Source    Source
	Files     []File
}

// SelectionError requires the caller to choose a Candidate.Path explicitly.
// Import never arbitrarily chooses among multiple skill directories.
type SelectionError struct {
	Candidates []Candidate `json:"candidates"`
}

func (e *SelectionError) Error() string {
	return fmt.Sprintf("发现 %d 个技能，请通过 path 明确选择包含 SKILL.md 的技能目录", len(e.Candidates))
}

// SourceError distinguishes remote-source failures from invalid user input or
// invalid packages. Status is a recommended HTTP response status, not necessarily
// the upstream status. Error deliberately excludes upstream response bodies.
// Cancellation uses 499; deadlines/timeouts use 504. Err supports errors.Is/As.
type SourceError struct {
	Status  int
	Message string
	Err     error
}

func (e *SourceError) Error() string   { return e.Message }
func (e *SourceError) Unwrap() error   { return e.Err }
func (e *SourceError) StatusCode() int { return e.Status }
