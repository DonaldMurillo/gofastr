package devbrowser

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/procalive"
	"github.com/chromedp/cdproto/target"
)

func TestPageLogLeavesOutWhatTheToolsLoad(t *testing.T) {
	const app = "http://127.0.0.1:8080"
	l := &pageLog{requests: []Request{
		{URL: app + "/__gofastr/runtime.js", Status: 200}, {URL: app + "/__livereload", Status: 200},
		{URL: app + "/__gofastr/live", Status: 500}, {URL: app + "/posts/__draft", Status: 200}, {URL: app + "/_health", Status: 200},
	}}
	_, requests := l.all()
	var got []string
	for _, r := range requests {
		got = append(got, r.URL[len(app):])
	}
	if want := []string{"/__gofastr/live", "/posts/__draft", "/_health"}; !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

func TestOnlyTheTabLoadsTheApp(t *testing.T) {
	const app, other = "http://127.0.0.1:8080", "http://127.0.0.1:9090/"
	l := &pageLog{}
	l.setHome(app)
	l.windowOpened(&target.Info{TargetID: "window", Type: "page", URL: other})
	for _, tc := range []struct {
		frame   target.ID
		url     string
		refused bool
	}{
		{"tab", app + "/next", false}, {"tab", other, true}, {"window", app + "/next", true}, {"window", other, true}, {"frame", other, false},
	} {
		if got := l.refuses("tab", tc.frame, tc.url); got != tc.refused {
			t.Errorf("SECURITY: [browser-escape] %s to %s: refused %v", tc.frame, tc.url, got)
		}
	}
}

// tempRoot makes a directory of the test's own the temp root.
func tempRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, root)
	}
	return root
}

// deadBrowser is the record of a browser that has ended.
var deadBrowser = sync.OnceValue(func() string {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		panic(err)
	}
	id := procalive.Identify(cmd.Process.Pid)
	cmd.Wait()
	return fmt.Sprintf("%d %d\n", id.PID, id.Start)
})

func TestSweepRemovesOnlyAbandonedProfiles(t *testing.T) {
	root := tempRoot(t)
	self := procalive.Identify(os.Getpid())
	dead, alive := deadBrowser(), fmt.Sprintf("%d %d\n", self.PID, self.Start)
	for _, c := range []struct {
		name, dir, record string
		gone              bool
	}{
		{"its command and browser are gone", profilePrefix + "dead", dead, true},
		{"its browser still runs", profilePrefix + "alive", alive, false},
		{"it names no browser", profilePrefix + "unnamed", "", false},
		{"its record was cut short", profilePrefix + "short", "1", false},
		{"another tool made it", "chromedp-runner1", dead, false},
	} {
		dir := filepath.Join(root, c.dir)
		if err := os.MkdirAll(filepath.Join(dir, "Default"), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"Default/Cookies", profileRecord} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(c.record), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		SweepProfiles()
		if gone(dir) != c.gone || isDir(filepath.Join(dir, "Default")) == c.gone {
			t.Errorf("%s: gone is %v, want %v", c.name, !c.gone, c.gone)
		}
	}

	bare := filepath.Join(root, profilePrefix+"bare")
	if err := os.Mkdir(bare, 0o700); err != nil {
		t.Fatal(err)
	}
	if SweepProfiles(); !isDir(bare) {
		t.Error("a directory with no record was removed")
	}
}

// gone is false for a profile that was only set aside.
func gone(dir string) bool { return !isDir(dir) && !isDir(dir+asideSuffix) }

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// The lock alone keeps a profile: another container that shares the temp root sees no process of this one.
func TestSweepKeepsAProfileInUse(t *testing.T) {
	tempRoot(t)
	p, err := newProfile()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.record.WriteString(deadBrowser()); err != nil {
		t.Fatal(err)
	}
	if SweepProfiles(); !isDir(p.dir) {
		t.Fatal("a profile was removed under the command that made it")
	}
	if p.remove(); !gone(p.dir) {
		t.Error("remove left the profile")
	}
}

func abandonedProfile(t *testing.T, root, name string) string {
	t.Helper()
	dir := filepath.Join(root, profilePrefix+name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, profileRecord), []byte(deadBrowser()), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSweepFollowsNoLinkOutOfAProfile(t *testing.T) {
	root := tempRoot(t)
	outside := abandonedProfile(t, t.TempDir(), "outside")
	kept := filepath.Join(outside, "kept")
	if err := os.WriteFile(kept, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dir, swapped := abandonedProfile(t, root, "real"), abandonedProfile(t, root, "swapped")
	listed, err := os.Lstat(swapped)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(swapped); err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{swapped, filepath.Join(dir, "link")} {
		if err := os.Symlink(outside, link); err != nil {
			t.Skip("no symlinks here:", err)
		}
	}
	if r, err := openListed(swapped, listed); err == nil {
		r.Close()
		t.Error("a link put in the place of a listed profile was opened")
	}
	SweepProfiles()
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("a link led the sweep to another directory: %v", err)
	}
	if !gone(dir) {
		t.Error("the profile that holds a link stayed")
	}
}

func TestSweepTakesAnUnnamedProfileLater(t *testing.T) {
	dir := abandonedProfile(t, tempRoot(t), "unnamed")
	record := filepath.Join(dir, profileRecord)
	if err := os.WriteFile(record, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if SweepProfiles(); !isDir(dir) {
		t.Fatal("a profile whose browser may be starting was removed")
	}
	old := time.Now().Add(-2 * unnamedAge)
	if err := os.Chtimes(record, old, old); err != nil {
		t.Fatal(err)
	}
	if SweepProfiles(); !gone(dir) {
		t.Error("a profile whose start was cut short stays for good")
	}
}

// A browser process that outlives its command writes while the profile goes; the record stays until nothing else is left.
func TestALateWriteLeavesTheRecord(t *testing.T) {
	temp := tempRoot(t)
	for i := range 20 {
		dir := abandonedProfile(t, temp, fmt.Sprint("busy", i))
		stop, stopped := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(stopped)
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
					os.WriteFile(filepath.Join(dir, fmt.Sprint("late", n)), nil, 0o600)
				}
			}
		}()
		SweepProfiles()
		close(stop)
		<-stopped
		if SweepProfiles(); !gone(dir) {
			t.Fatal("a late write kept the profile from every later sweep")
		}
	}
}
