package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestAvatarGroupRendersAll(t *testing.T) {
	t.Parallel()
	out := string(AvatarGroup(AvatarGroupConfig{
		Avatars: []AvatarConfig{{Name: "Alice"}, {Name: "Bob"}, {Name: "Carol"}},
	}))
	if !strings.Contains(out, `role="group"`) {
		t.Errorf("expected role=group, got: %s", out)
	}
	if !strings.Contains(out, `aria-label="Avatars"`) {
		t.Errorf("expected aria-label, got: %s", out)
	}
	for _, name := range []string{"Alice", "Bob", "Carol"} {
		if !strings.Contains(out, name) {
			t.Errorf("expected %q in output, got: %s", name, out)
		}
	}
	if classTokenPresent(out, "fui-avatar-group__overflow") {
		t.Error("did not expect overflow indicator")
	}
}

func TestAvatarGroupOverflow(t *testing.T) {
	t.Parallel()
	avatars := []AvatarConfig{
		{Name: "Alice"}, {Name: "Bob"}, {Name: "Carol"},
		{Name: "Dave"}, {Name: "Eve"}, {Name: "Frank"}, {Name: "Grace"},
	}
	out := string(AvatarGroup(AvatarGroupConfig{
		Avatars: avatars,
		Max:     5,
	}))
	if !classTokenPresent(out, "fui-avatar-group__overflow") {
		t.Errorf("expected overflow indicator, got: %s", out)
	}
	if !strings.Contains(out, ">+2<") {
		t.Errorf("expected +2 overflow, got: %s", out)
	}
	if !strings.Contains(out, `aria-label="2 more"`) {
		t.Errorf("expected aria-label='2 more', got: %s", out)
	}
	// Frank / Grace should NOT be rendered (they're past Max=5).
	if strings.Contains(out, "Frank") || strings.Contains(out, "Grace") {
		t.Errorf("trailing avatars must not render past Max, got: %s", out)
	}
}

func TestAvatarGroupDefaultMaxFive(t *testing.T) {
	t.Parallel()
	avatars := make([]AvatarConfig, 7)
	for i := range avatars {
		avatars[i] = AvatarConfig{Name: string(rune('A'+i)) + "Person"}
	}
	out := string(AvatarGroup(AvatarGroupConfig{Avatars: avatars})) // Max=0 → 5
	if !strings.Contains(out, ">+2<") {
		t.Errorf("expected +2 overflow with default Max=5, got: %s", out)
	}
}

func TestAvatarGroupSizePropagates(t *testing.T) {
	t.Parallel()
	out := string(AvatarGroup(AvatarGroupConfig{
		Avatars: []AvatarConfig{{Name: "Alice"}, {Name: "Bob"}},
		Size:    AvatarLg,
	}))
	if !classTokenPresent(out, "fui-avatar-group--lg") {
		t.Errorf("expected fui-avatar-group--lg class, got: %s", out)
	}
	if !classTokenPresent(out, "fui-avatar--lg") {
		t.Errorf("expected Size to propagate to children (fui-avatar--lg), got: %s", out)
	}
}

func TestAvatarGroupChildSizeOverrides(t *testing.T) {
	t.Parallel()
	out := string(AvatarGroup(AvatarGroupConfig{
		Avatars: []AvatarConfig{
			{Name: "Alice", Size: AvatarXl},
			{Name: "Bob"},
		},
		Size: AvatarLg,
	}))
	if !classTokenPresent(out, "fui-avatar--xl") {
		t.Errorf("expected child Size=xl to be preserved, got: %s", out)
	}
}

func TestAvatarGroupPanicsOnEmpty(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("expected panic on empty Avatars")
		}
	}()
	AvatarGroup(AvatarGroupConfig{})
}

func TestAvatarGroupCustomLabel(t *testing.T) {
	t.Parallel()
	out := string(AvatarGroup(AvatarGroupConfig{
		Avatars: []AvatarConfig{{Name: "Alice"}},
		Label:   "Project team",
	}))
	if !strings.Contains(out, `aria-label="Project team"`) {
		t.Errorf("expected custom Label, got: %s", out)
	}
}

func TestAvatarGroupOverflowUsesAdaptiveSurfaceToken(t *testing.T) {
	t.Parallel()
	css := avatarGroupCSS(style.Theme{})
	for _, want := range []string{
		`background: var(--color-surface-soft, #F4F4F5)`,
		// A quarter of each avatar size, read through the avatar's own
		// knobs so a resized avatar keeps its overlap.
		`margin-inline-start: calc(var(--ui-avatar-size, 2.5rem) * -0.25)`,
		`margin-inline-start: calc(var(--ui-avatar-size-sm, 1.5rem) * -0.25)`,
		`margin-inline-start: calc(var(--ui-avatar-size-lg, 3rem) * -0.25)`,
		`margin-inline-start: calc(var(--ui-avatar-size-xl, 4rem) * -0.25)`,
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("AvatarGroup CSS missing %q:\n%s", want, css)
		}
	}
	if strings.Contains(css, `var(--color-muted`) {
		t.Fatalf("overflow chip references undefined --color-muted token:\n%s", css)
	}
}

func TestAvatarPresenceDotIsInsetInsideCorner(t *testing.T) {
	t.Parallel()
	css := avatarCSS(style.Theme{})
	for _, want := range []string{
		`inset-block-end: 0.0625rem`,
		`inset-inline-end: 0.0625rem`,
		`inline-size: 25%`,
		`min-inline-size: var(--ui-avatar-status-min-size, 6px)`,
		`max-inline-size: var(--ui-avatar-status-max-size, 12px)`,
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("avatar presence dot CSS missing %q:\n%s", want, css)
		}
	}
}

func TestAvatarGroupExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := AvatarGroup(AvatarGroupConfig{
		Avatars:    []AvatarConfig{{Name: "A"}},
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("group root missing data-test:\n%s", root)
	}
}
