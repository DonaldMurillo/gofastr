//go:build js

// Package idbvfs is a SQLite VFS on IndexedDB. Pages live in memory; Sync
// writes the dirty ones in one IndexedDB transaction and waits for it, so a
// commit is on disk whole or not at all. Waiting parks the goroutine, which
// returns to the browser's event loop.
package idbvfs

import (
	"errors"
	"io"
	"strings"
	"sync"
	"syscall/js"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/util/vfsutil"
	"github.com/ncruces/go-sqlite3/vfs"
)

const page = 4096

type file struct {
	mu    sync.Mutex
	pages [][]byte
	size  int64
	saved int64 // size on disk, in bytes
	dirty map[int64]bool

	shared            int
	reserved, pending bool
}

var (
	idb  js.Value
	main = &file{dirty: map[int64]bool{}}
)

// Await blocks the goroutine on an IDBRequest or IDBTransaction.
func await(v js.Value, ok string) (js.Value, error) {
	done := make(chan error, 1)
	res := js.FuncOf(func(js.Value, []js.Value) any { done <- nil; return nil })
	bad := js.FuncOf(func(js.Value, []js.Value) any {
		msg := "indexeddb failed"
		if e := v.Get("error"); e.Truthy() {
			msg = e.Get("name").String() + ": " + e.Get("message").String()
		}
		done <- errors.New(msg)
		return nil
	})
	defer res.Release()
	defer bad.Release()
	v.Set("on"+ok, res)
	v.Set("onerror", bad)
	v.Set("onabort", bad)
	err := <-done
	if err != nil {
		return js.Undefined(), err
	}
	if ok == "success" {
		return v.Get("result"), nil
	}
	return js.Undefined(), nil
}

// Open loads the database called name and registers the "idb" VFS.
func Open(name string) (loaded int, err error) {
	req := js.Global().Get("indexedDB").Call("open", name, 1)
	up := js.FuncOf(func(js.Value, []js.Value) any {
		req.Get("result").Call("createObjectStore", "pages")
		return nil
	})
	defer up.Release()
	req.Set("onupgradeneeded", up)
	if idb, err = await(req, "success"); err != nil {
		return 0, err
	}
	st := idb.Call("transaction", "pages", "readonly").Call("objectStore", "pages")
	vals, err := await(st.Call("getAll"), "success") // keys are 0..n-1, so values come in page order
	if err != nil {
		return 0, err
	}
	n := vals.Length()
	for i := range n {
		b := make([]byte, page)
		js.CopyBytesToGo(b, vals.Index(i))
		main.pages = append(main.pages, b)
	}
	main.size = int64(n) * page
	main.saved = main.size
	vfs.Register("idb", idbVFS{})
	return n, nil
}

type idbVFS struct{}

func (idbVFS) Open(name string, flags vfs.OpenFlag) (vfs.File, vfs.OpenFlag, error) {
	if flags&vfs.OPEN_MAIN_DB == 0 {
		return &vfsutil.SliceFile{}, flags | vfs.OPEN_MEMORY, nil
	}
	return &conn{f: main}, flags, nil
}
func (idbVFS) Delete(string, bool) error { return sqlite3.IOERR_DELETE_NOENT }
func (idbVFS) Access(n string, _ vfs.AccessFlag) (bool, error) {
	return !strings.HasSuffix(n, "-journal") && !strings.HasSuffix(n, "-wal") && main.size > 0, nil
}
func (idbVFS) FullPathname(n string) (string, error) { return n, nil }

type conn struct {
	f    *file
	lock vfs.LockLevel
}

func (c *conn) Close() error { return c.Unlock(vfs.LOCK_NONE) }

func (c *conn) ReadAt(b []byte, off int64) (int, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	n := 0
	for n < len(b) && off < c.f.size {
		m := copy(b[n:], c.f.pages[off/page][off%page:])
		n += m
		off += int64(m)
	}
	if n < len(b) {
		return n, io.EOF
	}
	return n, nil
}

func (c *conn) WriteAt(b []byte, off int64) (int, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	n := 0
	for n < len(b) {
		i := off / page
		for i >= int64(len(c.f.pages)) {
			c.f.pages = append(c.f.pages, make([]byte, page))
		}
		m := copy(c.f.pages[i][off%page:], b[n:])
		c.f.dirty[i] = true
		n += m
		off += int64(m)
	}
	c.f.size = max(c.f.size, off)
	return n, nil
}

func (c *conn) Truncate(size int64) error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	if size < c.f.size {
		c.f.pages = c.f.pages[:(size+page-1)/page]
		c.f.size = size
	}
	return nil
}

func (c *conn) Sync(vfs.SyncFlag) error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	if len(c.f.dirty) == 0 && c.f.saved == c.f.size {
		return nil
	}
	opts := js.Global().Get("Object").New()
	opts.Set("durability", "strict")
	tx := idb.Call("transaction", "pages", "readwrite", opts)
	st := tx.Call("objectStore", "pages")
	for i := range c.f.dirty {
		if i < int64(len(c.f.pages)) {
			u := js.Global().Get("Uint8Array").New(page)
			js.CopyBytesToJS(u, c.f.pages[i])
			st.Call("put", u, i)
		}
	}
	if c.f.saved > c.f.size {
		st.Call("delete", js.Global().Get("IDBKeyRange").Call("lowerBound", len(c.f.pages)))
	}
	if _, err := await(tx, "complete"); err != nil {
		println("idb sync:", err.Error())
		return sqlite3.IOERR_FSYNC
	}
	clear(c.f.dirty)
	c.f.saved = c.f.size
	return nil
}

func (c *conn) Size() (int64, error) { c.f.mu.Lock(); defer c.f.mu.Unlock(); return c.f.size, nil }

func (c *conn) Lock(l vfs.LockLevel) error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	if c.lock >= l {
		return nil
	}
	switch l {
	case vfs.LOCK_SHARED:
		if c.f.pending {
			return sqlite3.BUSY
		}
		c.f.shared++
	case vfs.LOCK_RESERVED:
		if c.f.reserved {
			return sqlite3.BUSY
		}
		c.f.reserved = true
	case vfs.LOCK_EXCLUSIVE:
		c.f.pending, c.f.reserved = true, true
		c.lock = vfs.LOCK_PENDING
		if c.f.shared > 1 {
			return sqlite3.BUSY
		}
	}
	c.lock = l
	return nil
}

func (c *conn) Unlock(l vfs.LockLevel) error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	if c.lock <= l {
		return nil
	}
	if c.lock >= vfs.LOCK_RESERVED {
		c.f.reserved = false
	}
	if c.lock >= vfs.LOCK_PENDING {
		c.f.pending = false
	}
	if l < vfs.LOCK_SHARED {
		c.f.shared--
	}
	c.lock = l
	return nil
}

func (c *conn) CheckReservedLock() (bool, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	return c.f.reserved, nil
}
func (*conn) SectorSize() int { return page }
func (*conn) DeviceCharacteristics() vfs.DeviceCharacteristic {
	return vfs.IOCAP_ATOMIC | vfs.IOCAP_SAFE_APPEND | vfs.IOCAP_POWERSAFE_OVERWRITE
}
