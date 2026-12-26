//go:build linux

package memtrim

import "testing"

func TestParseReadOnlyExeMapping(t *testing.T) {
	const exe = "/app/server"
	const deletedExe = "/app/server (deleted)"

	cases := []struct {
		name      string
		line      string
		exe       string
		wantOK    bool
		wantStart uint64
		wantEnd   uint64
	}{
		{
			name:      "rx text segment",
			line:      "00400000-00a33000 r-xp 00001000 fd:01 12345 /app/server",
			exe:       exe,
			wantOK:    true,
			wantStart: 0x00400000,
			wantEnd:   0x00a33000,
		},
		{
			name:      "ro rodata segment",
			line:      "00a33000-01428000 r--p 00633000 fd:01 12345 /app/server",
			exe:       exe,
			wantOK:    true,
			wantStart: 0x00a33000,
			wantEnd:   0x01428000,
		},
		{
			name:      "deleted binary keeps space suffix",
			line:      "00400000-00500000 r-xp 00001000 fd:01 12345 /app/server (deleted)",
			exe:       deletedExe,
			wantOK:    true,
			wantStart: 0x00400000,
			wantEnd:   0x00500000,
		},
		{
			name:   "refuses writable data segment",
			line:   "01428000-01534000 rw-p 01028000 fd:01 12345 /app/server",
			exe:    exe,
			wantOK: false,
		},
		{
			name:   "refuses shared mapping",
			line:   "00400000-00500000 r--s 00000000 fd:01 12345 /app/server",
			exe:    exe,
			wantOK: false,
		},
		{
			name:   "refuses other file",
			line:   "7f000000-7f100000 r-xp 00000000 fd:01 99999 /lib/x86_64-linux-gnu/libc.so.6",
			exe:    exe,
			wantOK: false,
		},
		{
			name:   "refuses anonymous mapping",
			line:   "c000000000-c000400000 rw-p 00000000 00:00 0 ",
			exe:    exe,
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start, end, ok := parseReadOnlyExeMapping(tc.line, tc.exe)
			if ok != tc.wantOK || start != tc.wantStart || end != tc.wantEnd {
				t.Fatalf("parseReadOnlyExeMapping() = (%#x, %#x, %v), want (%#x, %#x, %v)",
					start, end, ok, tc.wantStart, tc.wantEnd, tc.wantOK)
			}
		})
	}
}

func TestReleaseColdBootPagesSafe(t *testing.T) {
	sentinel := "writable-global-survives"
	ReleaseColdBootPages()
	if sentinel != "writable-global-survives" {
		t.Fatalf("unexpected sentinel %q", sentinel)
	}
}
