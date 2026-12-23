package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

const fsReadLimit = 8 << 20

var errPathNotAllowed = &Error{Code: CodeDenied, Message: "path is not accessible"}

var fsPathSchema = json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)

func (b *Battery) fsCapability() Capability {
	return Capability{
		Name:        "fs",
		Description: "Read and write files the user picked through a dialog in this session, read and list under a folder the user picked, and show either in the system file manager.",
		Version:     1,
		Methods: []Method{
			{
				Name:        "readText",
				Description: "Reads a UTF-8 text file (at most 8 MiB) from the allow-list or under a picked folder.",
				Permission:  "fs:read",
				Input:       fsPathSchema,
				Output:      json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`),
				Handler:     b.fsReadText,
			},
			{
				Name:        "writeText",
				Description: "Writes a text file atomically (temp file + rename) to the allow-list; new files are 0600.",
				Permission:  "fs:write",
				Input: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"text":{"type":"string"}},` +
					`"required":["path","text"]}`),
				Handler: b.fsWriteText,
			},
			{
				Name:        "stat",
				Description: "Returns size, modification time, and directory flag for an allow-listed path or one under a picked folder.",
				Permission:  "fs:read",
				Input:       fsPathSchema,
				Output: json.RawMessage(`{"type":"object","properties":{` +
					`"size":{"type":"integer"},"modTime":{"type":"string"},"isDir":{"type":"boolean"}}}`),
				Handler: b.fsStat,
			},
			{
				Name:        "list",
				Description: "Lists a folder under a picked folder, the picked folder included: each entry's name and directory flag, sorted by name, at most 10000 (truncated is true past that).",
				Permission:  "fs:read",
				Input:       fsPathSchema,
				Output: json.RawMessage(`{"type":"object","properties":{` +
					`"entries":{"type":"array","items":{"type":"object","properties":{"name":{"type":"string"},"isDir":{"type":"boolean"}}}},` +
					`"truncated":{"type":"boolean"}}}`),
				Handler: b.fsList,
			},
			{
				Name:        "reveal",
				Description: "Opens the system file manager on the folder holding an allow-listed path, or one under a picked folder, with it selected; on a Linux desktop whose file manager cannot select, opens the folder alone.",
				Permission:  "fs:read",
				Input:       fsPathSchema,
				Handler: func(ctx context.Context, in json.RawMessage) (any, error) {
					return nil, b.showGranted(ctx, in, b.shell.FileManager().Reveal)
				},
			},
			{
				Name:        "showFolder",
				Description: "Opens a picked folder, or a folder under one, in the system file manager.",
				Permission:  "fs:read",
				Input:       fsPathSchema,
				Handler: func(ctx context.Context, in json.RawMessage) (any, error) {
					return nil, b.showGranted(ctx, in, b.shell.FileManager().ShowFolder)
				},
			},
		},
	}
}

func (b *Battery) fsReadText(_ context.Context, in json.RawMessage) (any, error) {
	req, derr := decodeFSPath(in)
	if derr != nil {
		return nil, derr
	}
	f, mapErr, err := resolveFS(b, req.Path, os.Open, (*os.Root).Open)
	if err != nil {
		return nil, mapErr(err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, fsReadLimit+1))
	if err != nil {
		return nil, mapErr(err)
	}
	if len(data) > fsReadLimit {
		return nil, &Error{Code: CodeInvalidInput, Message: "file is larger than the 8 MiB read limit"}
	}
	return fsTextOutput{Text: string(data)}, nil
}

func (b *Battery) fsWriteText(_ context.Context, in json.RawMessage) (any, error) {
	var req struct {
		Path string `json:"path"`
		Text string `json:"text"`
	}
	if err := decodeInput(in, &req); err != nil {
		return nil, err
	}
	if !b.pathAllowed(req.Path) {
		return nil, errPathNotAllowed
	}
	if _, err := atomicfile.WriteFileNoFollow(req.Path, []byte(req.Text), fileperm.RestrictOpenFile); err != nil {
		return nil, fsError(err)
	}
	return nil, nil
}

func (b *Battery) fsStat(_ context.Context, in json.RawMessage) (any, error) {
	info, _, err := b.statGranted(in)
	if err != nil {
		return nil, err
	}
	return fsStatOutput{
		Size:    info.Size(),
		ModTime: info.ModTime().UTC().Format(time.RFC3339Nano),
		IsDir:   info.IsDir(),
	}, nil
}

func (b *Battery) fsList(_ context.Context, in json.RawMessage) (any, error) {
	req, derr := decodeFSPath(in)
	if derr != nil {
		return nil, derr
	}
	root, rel, ok := b.folderGrant(req.Path)
	if !ok {
		return nil, errPathNotAllowed
	}
	defer root.Close()
	out, lerr := listFolder(root, rel)
	if lerr != nil {
		return nil, lerr
	}
	return out, nil
}

// showGranted hands the file manager a path the page was granted, resolved
// as fs.stat resolves it, so a link out of a picked folder is refused.
func (b *Battery) showGranted(ctx context.Context, in json.RawMessage, show func(context.Context, string) error) error {
	_, path, err := b.statGranted(in)
	if err != nil {
		return err
	}
	return show(ctx, path)
}

// statGranted stats the path in names, refusing one the page was not granted.
func (b *Battery) statGranted(in json.RawMessage) (fs.FileInfo, string, error) {
	req, derr := decodeFSPath(in)
	if derr != nil {
		return nil, "", derr
	}
	info, mapErr, err := resolveFS(b, req.Path, os.Stat, (*os.Root).Stat)
	if err != nil {
		return nil, "", mapErr(err)
	}
	return info, req.Path, nil
}

type fsPathInput struct {
	Path string `json:"path"`
}

func decodeFSPath(in json.RawMessage) (fsPathInput, *Error) {
	var req fsPathInput
	if err := decodeInput(in, &req); err != nil {
		return req, err
	}
	if req.Path == "" {
		return req, &Error{Code: CodeInvalidInput, Message: "path is required"}
	}
	return req, nil
}

func fsError(err error) *Error {
	if errors.Is(err, fs.ErrNotExist) {
		return &Error{Code: CodeNotFound, Message: "path does not exist"}
	}
	if errors.Is(err, fs.ErrPermission) {
		return &Error{Code: CodeDenied, Message: "path is not accessible"}
	}
	return &Error{Code: CodeInternal, Message: InternalErrorMsg}
}

// resolveFS runs the one filesystem call an allowed path permits: an
// allow-listed path through the OS, a picked folder's path through its
// root, closed after the call. It answers the mapper that turns the call's
// error, or the refusal, into what the page is told.
func resolveFS[T any](b *Battery, path string, plain func(string) (T, error), rooted func(*os.Root, string) (T, error)) (T, func(error) *Error, error) {
	if b.pathAllowed(path) {
		v, err := plain(path)
		return v, fsError, err
	}
	if root, rel, ok := b.folderGrant(path); ok {
		v, err := rooted(root, rel)
		root.Close()
		return v, folderError, err
	}
	var zero T
	return zero, func(error) *Error { return errPathNotAllowed }, errPathNotAllowed
}

// AllowPath puts p on the fs allow-list: p must be absolute; the list
// stores filepath.Clean(p) AND, when the path exists, its
// filepath.EvalSymlinks resolution (for a missing path, its deepest
// The write replaces the final directory entry, including a symlink.
func (b *Battery) AllowPath(p string) error {
	if !filepath.IsAbs(p) {
		return errors.New("desktop: AllowPath requires an absolute path")
	}
	clean := filepath.Clean(p)
	b.allowMu.Lock()
	b.allowPaths[clean] = struct{}{}
	b.allowMu.Unlock()
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		b.allowMu.Lock()
		b.allowPaths[resolved] = struct{}{}
		b.allowMu.Unlock()
	} else {
		if resolved := resolveExistingAncestor(p); resolved != "" && resolved != clean {
			b.allowMu.Lock()
			b.allowPaths[resolved] = struct{}{}
			b.allowMu.Unlock()
		}
	}
	return nil
}

func resolveExistingAncestor(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	dir := filepath.Dir(p)
	if dir == p {
		return ""
	}
	r := resolveExistingAncestor(dir)
	if r == "" {
		return ""
	}
	return filepath.Join(r, filepath.Base(p))
}

func (b *Battery) pathAllowed(p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	b.allowMu.Lock()
	_, cleanOK := b.allowPaths[p]
	b.allowMu.Unlock()
	if !cleanOK {
		return false
	}
	if resolved := resolveExistingAncestor(p); resolved != p {
		b.allowMu.Lock()
		_, resolvedOK := b.allowPaths[resolved]
		b.allowMu.Unlock()
		return resolvedOK
	}
	return true
}

type fsTextOutput struct {
	Text string `json:"text"`
}

type fsStatOutput struct {
	Size    int64  `json:"size"`
	ModTime string `json:"modTime"`
	IsDir   bool   `json:"isDir"`
}
