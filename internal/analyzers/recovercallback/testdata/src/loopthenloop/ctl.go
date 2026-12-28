package loopthenloop

// control: same loop, nothing after it
func (h *Hub) RunCtl() {
	for m := range h.ch {
		h.OnMsg(m) // want `h\.OnMsg is invoked with no recover in`
	}
}
