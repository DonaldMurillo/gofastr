package runtime

import "testing"

// TestRefusedSubmitSkipsAnUnrenderedField: the first refused field sits
// in a container the page does not render (hidden, display:none or
// inert), so it cannot take focus; focus goes to the next refused field.
// Before the fix the focus call failed without a word and focus stayed
// on the Save button.
func TestRefusedSubmitSkipsAnUnrenderedField(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, wrap string }{
		{"hidden", `<div hidden>`},
		{"display none", `<div style="display:none">`},
		{"inert", `<div inert>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := focusAfterRefusal(t, `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">
  `+tc.wrap+`<div data-hui-field=""><label for="owner">Owner</label><input id="owner" name="owner" value=""></div></div>
  <div data-hui-field=""><label for="email">Email</label><input id="email" name="email" value=""></div>
  <button type="submit" id="go">Save</button>
</form>`, `{"owner":["is required"],"email":["is required"]}`, "email-error", nil, clickSave())
			if got != "email" {
				t.Errorf("focus after the refused submit is on %q, want the first refused field that can take it %q", got, "email")
			}
		})
	}
}
