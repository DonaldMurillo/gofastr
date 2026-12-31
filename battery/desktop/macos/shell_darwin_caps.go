//go:build darwin && (arm64 || amd64)

package macos

import (
	"context"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/objc"
)

const nsPasteboardTypeString = "public.utf8-plain-text"

const modalTimeout = 10 * time.Minute

func (s *darwinShell) Prompt(ctx context.Context, req desktop.PermissionRequest) (desktop.Decision, error) {
	if err := ctx.Err(); err != nil {
		return desktop.DecisionDeny, desktop.ErrCancelled
	}
	decision, queued := s.popPromptDecision()
	if queued {
		return decision, nil
	}

	var res promptResult
	words := desktop.PromptText(ctx, req)
	if err := s.onMainWithTimeout(modalTimeout, func() {
		alert := objc.ID(objc.Send(objc.ID(objc.Send(objc.Class("NSAlert"), objc.Sel("alloc"))), objc.Sel("init")))
		objc.Send(alert, objc.Sel("setMessageText:"), uintptr(objc.NSString(words.Message)))
		objc.Send(alert, objc.Sel("setInformativeText:"), uintptr(objc.NSString(req.Description)))
		objc.Send(alert, objc.Sel("addButtonWithTitle:"), uintptr(objc.NSString(words.Allow)))
		objc.Send(alert, objc.Sel("addButtonWithTitle:"), uintptr(objc.NSString(words.AllowOnce)))
		objc.Send(alert, objc.Sel("addButtonWithTitle:"), uintptr(objc.NSString(words.Deny)))
		switch objc.Send(alert, objc.Sel("runModal")) {
		case 1000:
			res.set(desktop.DecisionAllow)
		case 1001:
			res.set(desktop.DecisionAllowOnce)
		default:
			res.set(desktop.DecisionDeny)
		}
	}); err != nil {
		return desktop.DecisionDeny, &desktop.Error{Code: desktop.CodeInternal, Message: "permission alert timed out"}
	}
	return res.get(), nil
}

type promptResult struct {
	mu sync.Mutex
	d  desktop.Decision
}

func (p *promptResult) set(d desktop.Decision) {
	p.mu.Lock()
	p.d = d
	p.mu.Unlock()
}

func (p *promptResult) get() desktop.Decision {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.d
}

func (s *darwinShell) setPromptOverride(d desktop.Decision) {
	s.mu.Lock()
	s.promptQueue = append(s.promptQueue, d)
	s.mu.Unlock()
}

func (s *darwinShell) popPromptDecision() (desktop.Decision, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.promptQueue) == 0 {
		return 0, false
	}
	d := s.promptQueue[0]
	s.promptQueue = s.promptQueue[1:]
	return d, true
}

func (s *darwinShell) Clipboard() desktop.Clipboard { return s }

func generalPasteboard() objc.ID {
	return objc.ID(objc.Send(objc.Class("NSPasteboard"), objc.Sel("generalPasteboard")))
}

func (s *darwinShell) ReadText(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", desktop.ErrCancelled
	}
	var text string
	if err := s.onMain(func() {
		pb := generalPasteboard()
		if pb == 0 {
			return
		}
		if str := objc.Send(pb, objc.Sel("stringForType:"), uintptr(objc.NSString(nsPasteboardTypeString))); str != 0 {
			text = objc.GoString(objc.ID(str))
		}
	}); err != nil {
		return "", &desktop.Error{Code: desktop.CodeInternal, Message: desktop.InternalErrorMsg}
	}
	return text, nil
}

func (s *darwinShell) WriteText(ctx context.Context, text string) error {
	if err := ctx.Err(); err != nil {
		return desktop.ErrCancelled
	}
	if err := s.onMain(func() {
		pb := generalPasteboard()
		if pb == 0 {
			return
		}
		objc.Send(pb, objc.Sel("clearContents"))
		objc.Send(pb, objc.Sel("setString:forType:"), uintptr(objc.NSString(text)), uintptr(objc.NSString(nsPasteboardTypeString)))
	}); err != nil {
		return &desktop.Error{Code: desktop.CodeInternal, Message: desktop.InternalErrorMsg}
	}
	return nil
}

func (s *darwinShell) Dialogs() desktop.Dialogs { return s }

const nsModalOK = 1

func urlPath(u objc.ID) string {
	if u == 0 {
		return ""
	}
	return objc.GoString(objc.ID(objc.Send(u, objc.Sel("path"))))
}

func (s *darwinShell) OpenFile(ctx context.Context, opts desktop.OpenOptions) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, desktop.ErrCancelled
	}
	if _, err := desktop.CheckFileDialog(opts, ""); err != nil {
		return nil, err
	}
	var paths []string
	if err := s.runOpenPanel(func(panel objc.ID) {
		objc.Send(panel, objc.Sel("setAllowsMultipleSelection:"), boolArg(opts.Multiple))
		if types := allowedContentTypes(opts.Filters); types != 0 {
			objc.Send(panel, objc.Sel("setAllowedContentTypes:"), types)
		}
	}, func(urls objc.ID) {
		n := objc.Send(urls, objc.Sel("count"))
		for i := uintptr(0); i < n; i++ {
			if p := urlPath(objc.ID(objc.Send(urls, objc.Sel("objectAtIndex:"), i))); p != "" {
				paths = append(paths, p)
			}
		}
	}); err != nil {
		return nil, &desktop.Error{Code: desktop.CodeInternal, Message: desktop.InternalErrorMsg}
	}
	if paths == nil {
		return nil, desktop.ErrCancelled
	}
	return paths, nil
}

// runOpenPanel shows a file panel set up by configure and hands picked its URLs, both on the main thread; a cancelled panel picks nothing.
func (s *darwinShell) runOpenPanel(configure, picked func(objc.ID)) error {
	return s.onMainWithTimeout(modalTimeout, func() {
		panel := objc.ID(objc.Send(objc.ID(objc.Send(objc.Class("NSOpenPanel"), objc.Sel("alloc"))), objc.Sel("init")))
		objc.Send(panel, objc.Sel("setCanChooseFiles:"), 1)
		objc.Send(panel, objc.Sel("setCanChooseDirectories:"), 0)
		configure(panel)
		if s.panelOpens != nil {
			s.panelOpens(panel)
		}
		if objc.Send(panel, objc.Sel("runModal")) == nsModalOK {
			picked(objc.ID(objc.Send(panel, objc.Sel("URLs"))))
		}
	})
}

func (s *darwinShell) SaveFile(ctx context.Context, opts desktop.SaveOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", desktop.ErrCancelled
	}
	if _, err := desktop.CheckFileDialog(desktop.OpenOptions{}, opts.DefaultName); err != nil {
		return "", err
	}
	return s.runSavePanel(opts.DefaultName)
}

func (s *darwinShell) runSavePanel(name string) (string, error) {
	var path string
	ok := false
	if err := s.onMainWithTimeout(modalTimeout, func() {
		panel := objc.ID(objc.Send(objc.ID(objc.Send(objc.Class("NSSavePanel"), objc.Sel("alloc"))), objc.Sel("init")))
		if name != "" {
			objc.Send(panel, objc.Sel("setNameFieldStringValue:"), uintptr(objc.NSString(name)))
		}
		if s.panelOpens != nil {
			s.panelOpens(panel)
		}
		if objc.Send(panel, objc.Sel("runModal")) != nsModalOK {
			return
		}
		if p := urlPath(objc.ID(objc.Send(panel, objc.Sel("URL")))); p != "" {
			path = p
			ok = true
		}
	}); err != nil {
		return "", &desktop.Error{Code: desktop.CodeInternal, Message: desktop.InternalErrorMsg}
	}
	if !ok {
		return "", desktop.ErrCancelled
	}
	return path, nil
}

func (s *darwinShell) OpenFolder(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", desktop.ErrCancelled
	}
	var path string
	ok := false
	if err := s.onMainWithTimeout(modalTimeout, func() {
		panel := objc.ID(objc.Send(objc.ID(objc.Send(objc.Class("NSOpenPanel"), objc.Sel("alloc"))), objc.Sel("init")))
		objc.Send(panel, objc.Sel("setCanChooseFiles:"), 0)
		objc.Send(panel, objc.Sel("setCanChooseDirectories:"), 1)
		if objc.Send(panel, objc.Sel("runModal")) != nsModalOK {
			return
		}
		if p := urlPath(objc.ID(objc.Send(panel, objc.Sel("URL")))); p != "" {
			path = p
			ok = true
		}
	}); err != nil {
		return "", &desktop.Error{Code: desktop.CodeInternal, Message: desktop.InternalErrorMsg}
	}
	if !ok {
		return "", desktop.ErrCancelled
	}
	return path, nil
}

var utiOnce sync.Once
var utiAvailable bool

func loadUTIs() bool {
	utiOnce.Do(func() {
		_, err := objc.DlopenGlobal("/System/Library/Frameworks/UniformTypeIdentifiers.framework/UniformTypeIdentifiers")
		utiAvailable = err == nil
	})
	return utiAvailable
}

func allowedContentTypes(filters []desktop.FileFilter) uintptr {
	if len(filters) == 0 || !loadUTIs() {
		return 0
	}
	arr := objc.ID(objc.Send(objc.Class("NSMutableArray"), objc.Sel("array")))
	if arr == 0 {
		return 0
	}
	added := uintptr(0)
	for _, f := range filters {
		for _, ext := range f.Extensions {
			t := objc.Send(objc.Class("UTType"), objc.Sel("typeWithFilenameExtension:"), uintptr(objc.NSString(ext)))
			if t == 0 {
				continue
			}
			objc.Send(arr, objc.Sel("addObject:"), t)
			added++
		}
	}
	if added == 0 {
		return 0
	}
	return uintptr(arr)
}
