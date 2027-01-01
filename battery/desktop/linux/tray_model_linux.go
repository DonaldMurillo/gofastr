//go:build linux && (amd64 || arm64)

package linux

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"slices"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"golang.org/x/image/draw"
)

const (
	trayTextLimit  = 4096
	trayNodeLimit  = 128
	trayDepthLimit = 8
	trayIconLimit  = 1 << 20
	trayIconSource = 1024 // largest PNG side decoded
	trayIconSide   = 256  // largest side sent over the bus
)

type trayNode struct {
	id       int32
	plan     desktop.MenuItemPlan
	actionID string
	children []*trayNode
}

func (n *trayNode) enabled() bool {
	return !n.plan.Sep && (len(n.children) > 0 || n.actionID != "" || n.plan.Role != "")
}

type trayModel struct {
	id, title, tooltip string
	width, height      int
	argb               []byte
	root               *trayNode
	nodes              map[int32]*trayNode
}

func validTrayText(s string) bool {
	return len(s) <= trayTextLimit && textsafe.Storable(s)
}

// checkTrayMenuSize bounds the raw tree before the planner recurses; direct
// Shell users need the same protection even if Battery.New did not validate
// their menu.
func checkTrayMenuSize(items []desktop.MenuItem, depth int, count *int) error {
	if depth > trayDepthLimit {
		return errors.New("desktop/linux: tray menu is too deep")
	}
	for _, item := range items {
		*count++
		if *count > trayNodeLimit-4 {
			return errors.New("desktop/linux: tray menu has too many items")
		}
		if err := checkTrayMenuSize(item.Children, depth+1, count); err != nil {
			return err
		}
	}
	return nil
}

// planTrayRows plans the app's rows and adds the Show and Quit it has not put
// at the top level itself. An empty menu must never strand a window.
func planTrayRows(ctx context.Context, cfg desktop.WindowConfig, ids *[]string) []desktop.MenuItemPlan {
	configured := *cfg.Tray
	configured.CloseHidesWindow = false
	rows := desktop.PlanTrayMenu(ctx, &configured, cfg.Title, ids)
	standard := &desktop.Tray{Menu: &desktop.Menu{Items: []desktop.MenuItem{{Role: desktop.RoleShow}, {Role: desktop.RoleQuit}}}}
	var recoveryIDs []string
	recovery := slices.DeleteFunc(desktop.PlanTrayMenu(ctx, standard, cfg.Title, &recoveryIDs), func(r desktop.MenuItemPlan) bool {
		return slices.ContainsFunc(rows, func(own desktop.MenuItemPlan) bool { return own.Role == r.Role })
	})
	if len(rows) > 0 && len(recovery) > 0 {
		rows = append(rows, desktop.MenuItemPlan{Sep: true})
	}
	return append(rows, recovery...)
}

func checkTrayConfig(cfg desktop.WindowConfig) error {
	if cfg.Tray == nil {
		return errors.New("desktop/linux: no tray configured")
	}
	if !validTrayText(cfg.AppID) || !validTrayText(cfg.Title) || !validTrayText(cfg.Tray.Title) {
		return errors.New("desktop/linux: invalid tray identity/title")
	}
	if cfg.Tray.Menu != nil {
		count := 0
		return checkTrayMenuSize(cfg.Tray.Menu.Items, 0, &count)
	}
	return nil
}

func newTrayModel(ctx context.Context, cfg desktop.WindowConfig) (*trayModel, error) {
	if err := checkTrayConfig(cfg); err != nil {
		return nil, err
	}
	m := &trayModel{id: cfg.AppID, title: cfg.Tray.Title, tooltip: cfg.Tray.Tooltip.Text(ctx), nodes: make(map[int32]*trayNode)}
	if m.id == "" {
		m.id = "gofastr"
	}
	if !validTrayText(m.tooltip) {
		return nil, errors.New("desktop/linux: invalid tray tooltip")
	}
	var err error
	m.width, m.height, m.argb, err = trayIcon(cfg.Tray.Icon)
	if err != nil {
		return nil, err
	}
	var ids []string
	rows := planTrayRows(ctx, cfg, &ids)
	m.root = &trayNode{id: 0}
	m.nodes[0] = m.root
	if err := m.addRows(m.root, rows, ids); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *trayModel) addRows(parent *trayNode, rows []desktop.MenuItemPlan, ids []string) error {
	for _, row := range rows {
		if !validTrayText(row.Title) {
			return errors.New("desktop/linux: invalid tray menu title")
		}
		n := &trayNode{id: int32(len(m.nodes)), plan: row}
		if row.Action && row.Tag >= 0 && row.Tag < len(ids) {
			n.actionID = ids[row.Tag]
		}
		m.nodes[n.id] = n
		parent.children = append(parent.children, n)
		if err := m.addRows(n, row.Submenu, ids); err != nil {
			return err
		}
	}
	return nil
}

// defaultTrayIcon is a white square on dark grey, 24 by 24.
func defaultTrayIcon() []byte {
	out := make([]byte, 0, 24*24*4)
	for y := range 24 {
		for x := range 24 {
			v := byte(32)
			if x >= 5 && x < 19 && y >= 5 && y < 19 {
				v = 255
			}
			out = append(out, 255, v, v, v)
		}
	}
	return out
}

func trayIcon(data []byte) (int, int, []byte, error) {
	if len(data) == 0 {
		return 24, 24, defaultTrayIcon(), nil
	}
	if len(data) > trayIconLimit {
		return 0, 0, nil, errors.New("desktop/linux: tray PNG exceeds 1 MiB")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > trayIconSource || cfg.Height > trayIconSource {
		return 0, 0, nil, errors.New("desktop/linux: tray icon must be a valid PNG no larger than 1024x1024")
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return 0, 0, nil, errors.New("desktop/linux: invalid tray PNG")
	}
	img = shrinkTrayIcon(img)
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	out := make([]byte, width*height*4)
	origin := img.Bounds().Min
	for y := range height {
		for x := range width {
			c := color.NRGBAModel.Convert(img.At(origin.X+x, origin.Y+y)).(color.NRGBA)
			i := (y*width + x) * 4
			// SNI uses non-premultiplied, network-order ARGB32.
			out[i] = c.A
			out[i+1] = c.R
			out[i+2] = c.G
			out[i+3] = c.B
		}
	}
	return width, height, out, nil
}

// shrinkTrayIcon scales img down to the largest side sent over the bus.
func shrinkTrayIcon(img image.Image) image.Image {
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	side := max(width, height)
	if side <= trayIconSide {
		return img
	}
	small := image.NewNRGBA(image.Rect(0, 0, max(1, width*trayIconSide/side), max(1, height*trayIconSide/side)))
	draw.CatmullRom.Scale(small, small.Bounds(), img, img.Bounds(), draw.Src, nil)
	return small
}
