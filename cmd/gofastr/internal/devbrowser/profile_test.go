package devbrowser

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/procalive"
)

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
		if _, err := os.Stat(filepath.Join(dir, "Default", "Cookies")); os.IsNotExist(err) != c.gone {
			t.Errorf("%s: gone is %v, want %v", c.name, !c.gone, c.gone)
		}
		if _, err := os.Stat(dir); os.IsNotExist(err) != c.gone {
			t.Errorf("%s: the directory: %v", c.name, err)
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
	if p.remove(); isDir(p.dir) {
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
	if isDir(dir) {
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
	if SweepProfiles(); isDir(dir) {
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
		if SweepProfiles(); isDir(dir) {
			t.Fatal("a late write kept the profile from every later sweep")
		}
	}
}
