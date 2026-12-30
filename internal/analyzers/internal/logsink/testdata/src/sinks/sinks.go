// Package sinks pins which calls count as a log sink and which of their
// arguments carry logged values.
package sinks

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
)

type fake struct{}

func (fake) Info(msg string, args ...any) {}
func (fake) Log(args ...any)              {}
func (fake) Println(args ...any)          {}
func (fake) Write(p []byte) (int, error)  { return len(p), nil }

var (
	out          io.Writer = os.Stdout
	errOut, sink           = os.Stderr, io.Discard
	rebound      io.Writer = os.Stdout
)

func slogShapes(ctx context.Context, l *slog.Logger, user, id string) {
	_ = slog.String("user", user) // want `^slog.String/slog.Any <user>$`
	_ = slog.Any("id", id)        // want `^slog.String/slog.Any <id>$`
	_ = slog.String
	_ = slog.Int("n", 1)
	slog.Info("m", "user", user, "id", id)   // want `^slog.Debug/Info/Warn/Error key-value <"m", user, id>$`
	slog.Debug("m")                          // want `^slog.Debug/Info/Warn/Error key-value <"m">$`
	l.Warn("m", "user", user)                // want `^slog.Debug/Info/Warn/Error key-value <"m", user>$`
	l.ErrorContext(ctx, "m", "user", user)   // want `^slog.Debug/Info/Warn/Error key-value <"m", user>$`
	slog.InfoContext(ctx, "m")               // want `^slog.Debug/Info/Warn/Error key-value <"m">$`
	l.Log(ctx, slog.LevelInfo, "m", "k", id) // want `^slog.Log key-value <"m", id>$`
	slog.Log(ctx, slog.LevelInfo, "m")       // want `^slog.Log key-value <"m">$`
	l.With("k", id)
	fake{}.Info("m", "user", user)
	fake{}.Log(user)
	func() {}()
}

func stdLogShapes(l *log.Logger, user string) {
	log.Printf("user %s", user) // want `^std log print <"user %s", user>$`
	log.Println(user)           // want `^std log print <user>$`
	l.Print(user)               // want `^std log print <user>$`
	l.Fatalf("%s", user)        // want `^std log print <"%s", user>$`
	log.Panicln(user)           // want `^std log print <user>$`
	l.SetPrefix(user)
	fake{}.Println(user)
}

func streamShapes(user string, buf *bytes.Buffer, sb *strings.Builder) {
	fmt.Println(user)                    // want `^stdout/stderr print <user>$`
	fmt.Printf("%s\n", user)             // want `^stdout/stderr print <"%s\\n", user>$`
	fmt.Print(user)                      // want `^stdout/stderr print <user>$`
	fmt.Fprintln(os.Stderr, user)        // want `^stdout/stderr print <user>$`
	fmt.Fprintf((os.Stdout), "%s", user) // want `^stdout/stderr print <"%s", user>$`
	fmt.Fprint(out, user)                // want `^stdout/stderr print <user>$`
	fmt.Fprint(errOut, user)             // want `^stdout/stderr print <user>$`
	os.Stdout.WriteString(user)          // want `^stdout/stderr print <user>$`
	os.Stderr.Write([]byte(user))        // want `^stdout/stderr print <\[\]byte\(user\)>$`
	fmt.Fprint(sink, user)
	fmt.Fprint(rebound, user)
	fmt.Fprint(buf, user)
	fmt.Fprint(os.Stdin, user)
	fmt.Fprint(local(), user)
	sb.WriteString(user)
	buf.Write([]byte(user))
	fake{}.Write(nil)
	_ = fmt.Sprintf("%s", user)
	w := os.Stderr
	fmt.Fprintln(w, user) // want `^stdout/stderr print <user>$`
}

func local() io.Writer { return os.Stdout }

func rebind() { rebound = io.Discard }
