package localfirst

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
)

// turn is where a change stands that the server has not saved in this sync.
type turn int

const (
	putOff turn = iota + 1 // it goes once more after the others, for it may need one of them
	lastTry
	nextSync // the server failed on it
)

// pass is one sync: how its changes fare, and the lap it is on.
type pass struct {
	turns map[key]turn
	lap
	repeated bool // a lap was made again for a row that did not fit
}

// lap is one comparison of the server's rows with this copy's, over as many
// answers as the rows need.
type lap struct {
	from    *cursor
	over    bool
	sent    bool  // changes went with it
	late    bool  // some of them after their rows may have been compared
	aside   bool  // a row had a value that another one here holds
	stuck   error // the same, and no change of the person's is to blame
	unfit   error // why a row can not be stored
	leftOut string
}

func newPass() *pass { return &pass{turns: map[key]turn{}} }

// waits reports whether k's change is not for the next request.
func (p *pass) waits(k key) bool { return p.turns[k] == putOff || p.turns[k] == nextSync }

// putOff has a change the server did not save go once more, which is worth it
// only if the server saves others meanwhile.
func (p *pass) putOff(k key, others bool) bool {
	if others && p.turns[k] == 0 {
		p.turns[k] = putOff
	}
	return p.turns[k] == putOff
}

// release lets the changes that were put off go, and reports whether there are any.
func (p *pass) release() (any bool) {
	for k, t := range p.turns {
		if t == putOff {
			p.turns[k], any = lastTry, true
		}
	}
	return any
}

func (p *pass) failures() (n int) {
	for _, t := range p.turns {
		if t == nextSync {
			n++
		}
	}
	return n
}

// heard takes note of an answer whose rows are stored, and reports whether another
// request has to follow for the rows alone.
func (p *pass) heard(ctx context.Context, tx *sql.Tx, out *outgoing, in syncResponse) (more bool, err error) {
	if len(out.sent) > 0 {
		p.sent, p.late = true, p.late || p.from != nil
	}
	p.leftOut = cmp.Or(p.leftOut, in.Problem)
	if p.from = in.Next; p.from != nil {
		return true, nil
	}
	p.over = true
	// What was in a row's way can have changed with a later answer.
	if p.aside && !p.repeated {
		p.repeated = true
		return true, nil
	}
	p.unfit = cmp.Or(p.unfit, p.stuck)
	if p.late || !p.sent {
		return p.late, nil
	}
	return unseen(ctx, tx)
}

// unseen reports a row that was sent and that no answer held. The server has
// it no more, but could not say so of a row this copy had not named.
func unseen(ctx context.Context, tx *sql.Tx) (found bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM _localfirst_base WHERE version = '')`).Scan(&found)
	return found, err
}

// missing is why a row of the server's is not in this browser.
func (p *pass) missing() error {
	if p.leftOut != "" {
		return errors.New("localfirst: the server left rows out: " + p.leftOut)
	}
	return p.unfit
}
