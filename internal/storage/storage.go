// Package storage defines what Trove needs from a place that keeps files.
// Google Drive is the first adapter; others plug in by implementing Adapter.
package storage

import (
	"context"
	"errors"
	"io"
	"time"
)

// Errors every adapter must map its own failures to.
var (
	ErrNotFound       = errors.New("storage: file not found")
	ErrUnauthorized   = errors.New("storage: account must be reconnected")
	ErrRateLimited    = errors.New("storage: too many requests")
	ErrRefused        = errors.New("storage: this file can't be downloaded")
	ErrFull           = errors.New("storage: account is full")
	ErrCursorExpired  = errors.New("storage: cursor expired, list everything again")
	ErrSessionExpired = errors.New("storage: upload session expired, start again")
	ErrBadPart        = errors.New("storage: the file is shorter than that")
	ErrBadPiece       = errors.New("storage: piece has the wrong size or position")
)

// Adapter is one connected account.
type Adapter interface {
	// Space reports how full the account is.
	Space(ctx context.Context) (Space, error)
	// List returns one page of files that are not in the trash. An empty
	// pageToken starts at the beginning; an empty Page.Next marks the end.
	List(ctx context.Context, pageToken string) (Page, error)
	// Cursor marks this moment, for asking Changes what happened since.
	Cursor(ctx context.Context) (string, error)
	// Changes returns what happened after the cursor.
	Changes(ctx context.Context, cursor string) (Changes, error)
	// Stat asks for one file as it is now. Files in the trash are ErrNotFound.
	Stat(ctx context.Context, id string) (File, error)
	// Open streams a file's content. The caller closes it. The size is what
	// will be sent now, or -1 when unknown; reading fails if less arrives.
	Open(ctx context.Context, id string) (content io.ReadCloser, size int64, err error)
	// OpenPart is Open for the bytes from offset on, at most length of them; a
	// negative length means all. It is ErrBadPart when the file ends before
	// offset. total is the full size now.
	OpenPart(ctx context.Context, id string, offset, length int64) (content io.ReadCloser, total int64, err error)
	// Versions lists the contents a file has had that still exist, newest first.
	// The first is the current one.
	Versions(ctx context.Context, id string) ([]Version, error)
	// OpenVersion is Open for one of the Versions.
	OpenVersion(ctx context.Context, id, version string) (content io.ReadCloser, size int64, err error)
	// Thumbnail streams a small picture of a file. The caller closes it. It is
	// ErrNotFound when the file has none.
	Thumbnail(ctx context.Context, id string) (picture io.ReadCloser, mimeType string, err error)
	// CreateFolder makes a new folder, even if there is one with this name. An
	// empty parentID means the top folder.
	CreateFolder(ctx context.Context, name, parentID string) (File, error)
	// Rename changes a file's name and keeps the given modified time. Files in
	// the trash are ErrNotFound.
	Rename(ctx context.Context, id, name string, modified time.Time) (File, error)
	// Move puts a file or folder into another folder. An empty parentID means
	// the top folder.
	Move(ctx context.Context, id, parentID string) (File, error)
	// MoveAs is Move and Rename in one step: never only one of them.
	MoveAs(ctx context.Context, id, parentID, name string, modified time.Time) (File, error)
	// Restore takes a file out of the trash. It is ErrNotFound when the file
	// stays there because its folder is in the trash.
	Restore(ctx context.Context, id string) (File, error)
	// ListTrash is List for the trash. Files that are only there because their
	// folder is are left out.
	ListTrash(ctx context.Context, pageToken string) (Page, error)
	// Trash moves a file or folder to the trash. Nothing deletes for good.
	Trash(ctx context.Context, id string) error
	// PieceSize is the number every piece but the last must be a multiple of.
	PieceSize() int64
	// StartUpload opens an upload that survives restarts and returns its session.
	StartUpload(ctx context.Context, f NewFile) (session string, err error)
	// UploadPiece sends the bytes starting at offset. total is the full file size.
	UploadPiece(ctx context.Context, session string, offset, total int64, piece []byte) (Progress, error)
	// UploadProgress asks how much of an interrupted upload has arrived.
	UploadProgress(ctx context.Context, session string, total int64) (Progress, error)
}

// Provider is a kind of storage that accounts can be connected from.
type Provider interface {
	// SignInURL is where the owner allows access. The verifier is a one-time
	// secret that Connect needs again.
	SignInURL(state, verifier string) string
	// Connect turns the code from a finished sign-in into an account and the
	// secret that opens it from now on.
	Connect(ctx context.Context, code, verifier string) (Account, string, error)
	// Open returns the adapter for a connected account.
	Open(secret string) Adapter
}

// Account identifies a connected account at its provider.
type Account struct {
	ID    string
	Email string
}

// Space is an account's storage in bytes.
type Space struct {
	Used int64
	// Limit is 0 when the account has no limit.
	Limit int64
}

// File describes a stored file or folder.
type File struct {
	ID   string
	Name string
	// ParentID is empty for files in the account's top folder.
	ParentID string
	MIMEType string
	IsFolder bool
	Size     int64
	Modified time.Time
	// SHA256 is lowercase hex. Empty for folders and for documents that only
	// exist online, such as Google Docs.
	SHA256 string
	// WebURL is set for documents that only exist online. They can't be
	// downloaded as they are, only opened there.
	WebURL string
}

// Version is one content of a file.
type Version struct {
	ID       string
	Modified time.Time
	Size     int64
	// Kept says that the storage won't delete this version by itself.
	Kept bool
}

// Page is one part of a file list.
type Page struct {
	Files []File
	Next  string
}

// Changes is one part of what happened to an account's files.
type Changes struct {
	Changed []File
	// Removed holds IDs that are deleted or in the trash. Files inside a
	// removed folder are not always named.
	Removed []string
	// Cursor continues after these changes.
	Cursor string
	// More says that asking again right away returns more.
	More bool
}

// NewFile describes a file about to be uploaded.
type NewFile struct {
	Name string
	// ParentID is empty for the account's top folder.
	ParentID string
	MIMEType string
	Size     int64
	Modified time.Time
}

// Progress is the state of an upload. File is set once it is complete.
type Progress struct {
	Received int64
	File     *File
}
