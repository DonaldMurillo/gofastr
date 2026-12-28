package handlerplus

import "net/http"

type Conn struct{}

func (c *Conn) ReadMessage() ([]byte, error) { return nil, nil }

type Hub struct {
	OnMsg func([]byte)
	conn  *Conn
}

// (b) handler-shaped loop, extra param or error result
func (h *Hub) ServeRoom(w http.ResponseWriter, r *http.Request, room string) {
	for {
		m, err := h.conn.ReadMessage()
		if err != nil {
			return
		}
		h.OnMsg(m) // want `h\.OnMsg is invoked with no recover in`
	}
}

func (h *Hub) ServeErr(w http.ResponseWriter, r *http.Request) error {
	for {
		m, err := h.conn.ReadMessage()
		if err != nil {
			return err
		}
		h.OnMsg(m) // want `h\.OnMsg is invoked with no recover in`
	}
}
