package readthenloop

type Conn struct{}

func (c *Conn) ReadMessage() ([]byte, error) { return nil, nil }

type Client struct {
	OnMsg func([]byte)
	conn  *Conn
	subs  []int
}

func (h *Client) ReadPump() {
	for {
		m, err := h.conn.ReadMessage()
		if err != nil {
			break
		}
		h.OnMsg(m) // want `h\.OnMsg is invoked with no recover in`
	}
	for i := 0; i < len(h.subs); i++ {
		h.subs[i] = 0
	}
}
