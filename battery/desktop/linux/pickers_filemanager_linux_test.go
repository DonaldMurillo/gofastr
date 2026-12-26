//go:build linux && (amd64 || arm64)

package linux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
)

const fileManagerTestXML = `<node><interface name="org.freedesktop.FileManager1">
<method name="ShowFolders"><arg type="as" direction="in"/><arg type="s" direction="in"/></method>
<method name="ShowItems"><arg type="as" direction="in"/><arg type="s" direction="in"/></method>
</interface></node>`

type fileManagerTestService struct {
	calls chan string
	hold  chan struct{}
}

func (*fileManagerTestService) property(_, _ string) uintptr { return 0 }
func (f *fileManagerTestService) method(_, name string, args uintptr) (uintptr, error) {
	uris := trayChild(args, 0)
	defer trayUnref(uris)
	call := name
	for i := range int(trayCall("g_variant_n_children", uris)) {
		item := trayChild(uris, i)
		uri, _ := trayReadString(item, 4096)
		trayUnref(item)
		call += " " + uri
	}
	f.calls <- call
	if f.hold != nil {
		<-f.hold
	}
	return trayTuple(), nil
}

func TestNativeFileManager(t *testing.T) {
	if os.Getenv("GOFASTR_LINUX_FILEMANAGER") != "1" {
		t.Skip("set GOFASTR_LINUX_FILEMANAGER=1 with GIO and dbus-daemon installed")
	}
	if role := os.Getenv("GOFASTR_FILEMANAGER_CHILD"); role != "" {
		fileManagerChildren[role](t, os.Getenv("GOFASTR_FILEMANAGER_ROOT"))
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for role := range fileManagerChildren {
		t.Run(role, func(t *testing.T) {
			address, _ := startOwnedActivationBus(t)
			root := t.TempDir()
			writeFolderApp(t, root)
			cmd := exec.Command(exe, "-test.run=^TestNativeFileManager$", "-test.v", "-test.timeout=60s")
			cmd.Env = append(os.Environ(),
				"GOFASTR_FILEMANAGER_CHILD="+role, "GOFASTR_FILEMANAGER_ROOT="+root,
				"DBUS_SESSION_BUS_ADDRESS="+address, "XDG_CURRENT_DESKTOP=", "XDG_CONFIG_DIRS="+root, "XDG_DATA_DIRS="+root,
				"XDG_CONFIG_HOME="+filepath.Join(root, "config"), "XDG_DATA_HOME="+filepath.Join(root, role))
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "--- PASS: TestNativeFileManager ") {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}

func writeFolderApp(t *testing.T, root string) {
	t.Helper()
	apps := filepath.Join(root, "default-app", "applications")
	script := filepath.Join(root, "open-folder")
	for name, body := range map[string]string{
		filepath.Join(apps, "test-folders.desktop"): "[Desktop Entry]\nType=Application\nName=Folders\nExec=" + script + " %f\nMimeType=inode/directory;\n",
		filepath.Join(apps, "mimeapps.list"):        "[Default Applications]\ninode/directory=test-folders.desktop\n",
		script:                                      "#!/bin/sh\nprintf %s \"$1\" > " + root + "/opened.tmp && mv " + root + "/opened.tmp " + root + "/opened\n",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

var fileManagerChildren = map[string]func(*testing.T, string){
	"service":     exerciseFileManagerService,
	"default-app": exerciseDefaultFolderApp,
	"none":        exerciseNoFileManager,
}

func fileManagerFixture(t *testing.T, root string) (folder, file string) {
	t.Helper()
	folder = filepath.Join(root, "Exported games #1 50% café")
	file = filepath.Join(folder, "a?b.txt")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return folder, file
}

func exerciseFileManagerService(t *testing.T, root string) {
	folder, file := fileManagerFixture(t, root)
	if err := loadTrayGIO(); err != nil {
		t.Fatal(err)
	}
	service := &fileManagerTestService{calls: make(chan string, 4)}
	b := newTrayBroker(&trayModel{}, nil, nil)
	if err := serveOnTestBus(b, fileManagerPath, fileManagerTestXML, fileManagerInterface, service); err != nil {
		t.Fatal(err)
	}
	defer b.close()
	fm, ctx := New().FileManager(), context.Background()
	if err := fm.Reveal(ctx, file); err != nil {
		t.Fatal(err)
	}
	if err := fm.ShowFolder(ctx, folder); err != nil {
		t.Fatal(err)
	}
	escaped := "file://" + root + "/Exported%20games%20%231%2050%25%20caf%C3%A9"
	if got, want := []string{<-service.calls, <-service.calls}, []string{"ShowItems " + escaped + "/a%3Fb.txt", "ShowFolders " + escaped}; !slices.Equal(got, want) {
		t.Fatalf("file manager calls = %q, want %q", got, want)
	}
	service.hold = make(chan struct{})
	defer close(service.hold)
	slow, cancel := context.WithCancel(ctx)
	result := make(chan error, 1)
	go func() { result <- fm.Reveal(slow, file) }()
	<-service.calls
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, desktop.ErrCancelled) {
			t.Fatalf("cancelled Reveal = %v, want ErrCancelled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Reveal ignored cancellation")
	}
}

func exerciseDefaultFolderApp(t *testing.T, root string) {
	folder, file := fileManagerFixture(t, root)
	fm := New().FileManager()
	for name, show := range map[string]func() error{
		"Reveal":     func() error { return fm.Reveal(context.Background(), file) },
		"ShowFolder": func() error { return fm.ShowFolder(context.Background(), folder) },
	} {
		if err := show(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		opened := filepath.Join(root, "opened")
		trayTestWait(t, name+" to open the folder", func() bool { _, err := os.Stat(opened); return err == nil })
		if got, err := os.ReadFile(opened); err != nil || string(got) != folder {
			t.Fatalf("%s opened %q (%v), want %q", name, got, err, folder)
		}
		if err := os.Remove(opened); err != nil {
			t.Fatal(err)
		}
	}
}

func exerciseNoFileManager(t *testing.T, root string) {
	_, file := fileManagerFixture(t, root)
	err := New().FileManager().Reveal(context.Background(), file)
	if de, ok := err.(*desktop.Error); !ok || de.Code != desktop.CodeUnsupported || strings.Contains(de.Message, root) {
		t.Fatalf("Reveal = %v, want unsupported without path", err)
	}
}

// --- Interactive pickers QA & opt-in ---

func interactivePickersEnabled(native, interactive string) bool {
	return native == "1" && interactive == "1"
}

func TestInteractivePickerOptIn(t *testing.T) {
	for _, native := range []string{"", "0", "1", "true"} {
		for _, interactive := range []string{"", "0", "1", "true"} {
			if got, want := interactivePickersEnabled(native, interactive), native == "1" && interactive == "1"; got != want {
				t.Fatalf("native=%q interactive=%q: %v != %v", native, interactive, got, want)
			}
		}
	}
}

func TestNativeInteractivePickers(t *testing.T) {
	if !interactivePickersEnabled(os.Getenv("GOFASTR_LINUX_NATIVE"), os.Getenv("GOFASTR_LINUX_INTERACTIVE")) {
		t.Skip("manual QA: set GOFASTR_LINUX_NATIVE=1 and GOFASTR_LINUX_INTERACTIVE=1 in a graphical session")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	input, existing := filepath.Join(root, "input.txt"), filepath.Join(root, "overwrite.txt")
	contents := []byte("GoFastr disposable picker fixture; do not modify.\n")
	for _, path := range []string{input, existing} {
		if err := os.WriteFile(path, contents, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	shell := New()
	result := make(chan error, 1)
	err := shell.Run(ctx, desktop.WindowConfig{Title: "GoFastr interactive picker QA", Width: 500, Height: 300}, func(desktop.Window) {
		go func() {
			defer shell.Quit()
			result <- exerciseInteractivePickers(ctx, t.Logf, shell.Dialogs(), root, input, existing)
		}()
	})
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shell exited before picker sequence completed")
	}
	for _, path := range []string{input, existing} {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, contents) {
			t.Fatalf("picker fixture changed: %s (%v)", path, err)
		}
	}
}

func exerciseInteractivePickers(ctx context.Context, logf func(string, ...any), dialogs desktop.Dialogs, root, input, existing string) error {
	logf("STEP 1/4: Open file %q", input)
	if paths, err := dialogs.OpenFile(ctx, desktop.OpenOptions{Filters: []desktop.FileFilter{{Name: "Text files", Extensions: []string{"txt"}}}}); err != nil || len(paths) != 1 || paths[0] != input {
		return fmt.Errorf("open file: %q (%v)", paths, err)
	}
	logf("STEP 2/4: Open folder %q", root)
	if path, err := dialogs.OpenFolder(ctx); err != nil || path != root {
		return fmt.Errorf("open folder: %q (%v)", path, err)
	}
	newPath := filepath.Join(root, "new.txt")
	logf("STEP 3/4: Save new file %q", newPath)
	if path, err := dialogs.SaveFile(ctx, desktop.SaveOptions{DefaultName: "new.txt"}); err != nil || path != newPath {
		return fmt.Errorf("new destination: %q (%v)", path, err)
	}
	if _, err := os.Lstat(newPath); !os.IsNotExist(err) {
		return fmt.Errorf("new destination created: %v", err)
	}
	logf("STEP 4/4: Overwrite existing %q", existing)
	if path, err := dialogs.SaveFile(ctx, desktop.SaveOptions{DefaultName: "overwrite.txt"}); err != nil || path != existing {
		return fmt.Errorf("overwrite destination: %q (%v)", path, err)
	}
	return nil
}
