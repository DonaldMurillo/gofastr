package loopthenloop

type Msg struct{ B []byte }

type Hub struct {
	OnMsg func(Msg)
	ch    chan Msg
	subs  []int
}

func (h *Hub) Run() {
	for m := range h.ch {
		h.OnMsg(m) // want `h\.OnMsg is invoked with no recover in`
	}
	for range h.subs {
		println("closed")
	}
}
