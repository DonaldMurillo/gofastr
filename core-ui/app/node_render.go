package app

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
	nethtml "golang.org/x/net/html"
)

// NodeLayoutFunc builds one layout layer's body as a lazy [render.Node] tree
// so the full page streams top-down into a single pooled [render.Buf].
type NodeLayoutFunc func(ctx context.Context, l *LayoutTree) render.Node

// NewNodeLayout creates a tree layout backed by a lazy [render.Node] builder.
// Single-layer full pages without outlets or screen-owned styles stream
// top-down into one pooled [render.Buf]; partial navigations, nested/outlet
// layouts, and WrapCtx reuse the same build function via pooled buffers.
func NewNodeLayout(name string, spec LayoutSpec, build NodeLayoutFunc) *Layout {
	if build == nil {
		panic("app: NewNodeLayout requires a non-nil build function")
	}
	l := NewLayout(name, spec, func(ctx context.Context, t *LayoutTree) render.HTML {
		w := render.AcquireBuf(4 << 10)
		defer render.ReleaseBuf(w)
		var excl [][2]int
		t.chromeExcl, t.chromeBuf = &excl, w
		cb := render.NewRegionBatch(layoutChromeCtx(ctx, t.key), 1)
		settled := false
		defer func() {
			if !settled {
				settleChromeBatch(cb, w, 0, t, excl, t.fills)
			}
			t.chromeExcl, t.chromeBuf, t.pendingAreas, t.usedMaterializedSlot = nil, nil, nil, false
		}()
		if n := build(cb.Context(0), t); n != nil {
			n.RenderTo(w)
		}
		settleChromeBatch(cb, w, 0, t, excl, t.fills)
		settled = true
		return w.HTML()
	})
	l.nodeBuild = build
	return l
}

func layoutChromeCtx(ctx context.Context, key string) context.Context {
	if key == "" || !render.HasIDScope(ctx) {
		return ctx
	}
	return render.WithIDNamespaceKind(ctx, 'k', idNamespace(key))
}

func routeAreaCtx(ctx context.Context, addr string) context.Context {
	if addr == "" || !render.HasIDScope(ctx) {
		return ctx
	}
	return render.WithIDNamespaceKind(ctx, 'r', idNamespace(addr))
}

// PrimaryNode returns a lazy [render.Node] for the layer's primary outlet so
// the screen renders directly into the single page buffer with zero copies.
func (t *LayoutTree) PrimaryNode() render.Node {
	if t.collect {
		if t.outermost {
			render.ReserveID(t.ctx, "main-content")
		}
		return render.HTML("")
	}
	return render.Func(func(w *render.Buf) {
		t.writePrimary(w)
	})
}

func (t *LayoutTree) writePrimary(w *render.Buf) {
	exclStart := w.Len()
	slotAttrs := html.Attrs{}
	if t.key != "" {
		slotAttrs["data-cui-layout-slot"] = t.key
	}
	for k, v := range t.vtCellAttrs(t.primaryTransition(), keyedSlotName("primary", t.primaryPickName())) {
		slotAttrs[k] = v
	}
	if t.outermost {
		slotAttrs["role"] = html.RoleMain
		slotAttrs["id"] = "main-content"
		slotAttrs["tabindex"] = "-1"
		t.writePrimaryShell(w, "main", slotAttrs)
	} else {
		slotAttrs["class"] = "layout-content"
		if len(slotAttrs) > 1 {
			slotAttrs["tabindex"] = "-1"
		}
		t.writePrimaryShell(w, "div", slotAttrs)
	}
	var ld *Loading
	if t.spec != nil {
		ld = t.spec.Primary.Loading
	}
	if tpl := loadingTemplate(t.ctx, t.key, ld); tpl != "" {
		w.WriteHTML(tpl)
	}
	t.recordChromeExcl(w, exclStart)
}

func (t *LayoutTree) recordChromeExcl(w *render.Buf, start int) {
	if t.chromeExcl == nil {
		return
	}
	if w == t.chromeBuf {
		if w.Len() > start {
			*t.chromeExcl = append(*t.chromeExcl, [2]int{start, w.Len()})
		}
		return
	}
	t.usedMaterializedSlot = true
}

func (t *LayoutTree) writePrimaryShell(w *render.Buf, tag string, attrs html.Attrs) {
	w.PutByte('<')
	w.WriteString(tag)
	w.WriteAttrs(attrs)
	w.PutByte('>')
	if t.primaryStream != nil {
		t.primaryStream(w)
	} else {
		w.WriteHTML(t.primary)
	}
	w.WriteString("</")
	w.WriteString(tag)
	w.PutByte('>')
}

// RouteAreaNode renders a named route area as a lazy [render.Node]. On
// single-buffer full-page renders it streams directly into the document
// [render.Buf]; during partial-navigation area collection it delegates to
// [LayoutTree.RouteArea] with the same isolated area ID namespace.
func (t *LayoutTree) RouteAreaNode(name string, fn func(ctx context.Context, m Match) render.Node) render.Node {
	addr := t.key + "~" + name
	return render.Func(func(w *render.Buf) {
		if t.collect || t.fills != nil {
			exclStart := w.Len()
			w.WriteHTML(t.renderRouteAreaHTML(name, addr, routeAreaCtx(t.ctx, addr), true, func(ctx context.Context, m Match) render.HTML {
				if fn == nil {
					return ""
				}
				return render.Render(fn(ctx, m))
			}))
			t.recordChromeExcl(w, exclStart)
			return
		}
		t.writeRouteAreaNode(w, name, addr, fn)
	})
}

func (t *LayoutTree) writeRouteAreaNode(w *render.Buf, name, addr string, fn func(ctx context.Context, m Match) render.Node) {
	exclStart := w.Len()
	attrs, ld, inline, contents := t.routeAreaShellConfig(name, addr)
	tag := "div"
	if inline {
		tag = "span"
	}
	w.PutByte('<')
	w.WriteString(tag)
	w.WriteAttrs(attrs)
	if contents {
		w.WriteString(` data-cui-comp="cui-layout-area"`)
	}
	w.PutByte('>')
	t.writeRouteAreaBody(w, addr, fn)
	w.WriteString("</")
	w.WriteString(tag)
	w.PutByte('>')
	if tpl := loadingTemplate(t.ctx, addr, ld); tpl != "" {
		w.WriteHTML(tpl)
	}
	t.recordChromeExcl(w, exclStart)
}

func (t *LayoutTree) routeAreaShellConfig(name, addr string) (html.Attrs, *Loading, bool, bool) {
	attrs := html.Attrs{"data-cui-area": addr}
	if t.spec == nil {
		return attrs, nil, false, false
	}
	for _, a := range t.spec.Areas {
		if a.Name != name {
			continue
		}
		for k, v := range t.vtCellAttrs(a.Transition, a.Name) {
			attrs[k] = v
		}
		return attrs, a.Loading, a.Inline, a.Contents
	}
	return attrs, nil, false, false
}

func (t *LayoutTree) writeRouteAreaBody(w *render.Buf, addr string, fn func(ctx context.Context, m Match) render.Node) {
	ab := render.NewRegionBatch(routeAreaCtx(t.ctx, addr), 1)
	areaCtx := ab.Context(0)
	bodyStart := w.Len()
	if d, ok := t.guards[addr]; ok {
		switch d.kind {
		case DecisionBlock:
			return
		case DecisionRenderAlt:
			if d.factory != nil {
				containedGuardAltTo(areaCtx, d.factory, w)
			}
			t.finishRouteAreaBuf(ab, w, bodyStart)
			return
		}
	}
	if fn == nil {
		return
	}
	m, _ := MatchFromContext(t.ctx)
	writeContainedAreaNode(areaCtx, fn, m, w)
	t.finishRouteAreaBuf(ab, w, bodyStart)
}

func (t *LayoutTree) finishRouteAreaBuf(ab *render.RegionBatch, w *render.Buf, start int) {
	ab.ReserveRenderedBytes(0, w.Bytes()[start:])
	if t.chromeExcl != nil {
		t.pendingAreas = append(t.pendingAreas, ab)
		return
	}
	ab.SettleBuf(0, w, start)
}

// PlaceNode returns a lazy [render.Node] counterpart to [LayoutTree.Place],
// streaming the outlet directly into the layout buffer without forcing a
// materialized-slot HTML rescan of surrounding chrome.
func (t *LayoutTree) PlaceNode(o *Outlet) render.Node {
	if t.collect || o == nil {
		return render.HTML("")
	}
	if t.layout != nil && o.owner != t.layout {
		return render.HTML("")
	}
	return render.Func(func(w *render.Buf) {
		t.writePlace(w, o)
	})
}

func (t *LayoutTree) writePlace(w *render.Buf, o *Outlet) {
	exclStart := w.Len()
	addr := t.key + "#" + o.Name()
	attrs := html.Attrs{"data-cui-outlet": addr}
	pick, tr := "", o.Transition
	if len(o.Transitions) > 0 {
		pick, tr = keyedPick(t.ctx, o.TransitionFor, o.Transitions)
	}
	for k, v := range t.vtCellAttrs(tr, keyedSlotName(o.Name(), pick)) {
		attrs[k] = v
	}
	w.WriteString("<div")
	w.WriteAttrs(attrs)
	w.PutByte('>')
	if t.fills != nil {
		if tf, ok := t.fills.get(addr); ok {
			w.WriteHTML(tf.html)
		}
	}
	w.WriteString("</div>")
	if tpl := loadingTemplate(t.ctx, addr, o.Loading); tpl != "" {
		w.WriteHTML(tpl)
	}
	t.recordChromeExcl(w, exclStart)
}

func hasMaterializedSlotMarker(seg []byte) bool {
	return bytes.Contains(seg, []byte("data-cui-layout-slot")) ||
		bytes.Contains(seg, []byte("data-cui-outlet")) ||
		bytes.Contains(seg, []byte("data-cui-area")) ||
		bytes.Contains(seg, []byte("data-cui-loading"))
}

func settleChromeBatch(cb *render.RegionBatch, w *render.Buf, start int, t *LayoutTree, excl [][2]int, fills *fillSet) {
	reserveChromeSlices(cb, w.Bytes(), start, w.Len(), excl, t)
	settles := make([]func(render.HTML) render.HTML, 0, 1+len(t.pendingAreas))
	settles = append(settles, cb.SettleBuf(0, w, start))
	for _, ab := range t.pendingAreas {
		settles = append(settles, ab.SettleBuf(0, w, start))
	}
	settleLayerFills(fills, settles)
}

func reserveChromeSlices(b *render.RegionBatch, buf []byte, start, end int, excl [][2]int, t *LayoutTree) {
	if start >= end {
		return
	}
	reserveSeg := func(seg []byte) {
		if !bytes.ContainsAny(seg, "iI") {
			return
		}
		if t.usedMaterializedSlot && t.key != "" && hasMaterializedSlotMarker(seg) {
			reserveChromeExcludingSlots(b, seg, t.key)
			return
		}
		b.ReserveRenderedBytes(0, seg)
	}
	pos := start
	for _, r := range excl {
		if pos >= end {
			break
		}
		if r[0] > pos {
			reserveSeg(buf[pos:min(r[0], end)])
		}
		if r[1] > pos {
			pos = r[1]
		}
	}
	if pos < end {
		reserveSeg(buf[pos:end])
	}
}

func reserveChromeExcludingSlots(b *render.RegionBatch, seg []byte, key string) {
	z := nethtml.NewTokenizer(bytes.NewReader(seg))
	skipTag, skipDepth := "", 0
	for {
		tt := z.Next()
		if tt == nethtml.ErrorToken {
			return
		}
		if tt == nethtml.StartTagToken || tt == nethtml.SelfClosingTagToken {
			handleChromeStartTag(b, z, tt == nethtml.StartTagToken, key, &skipTag, &skipDepth)
		} else if tt == nethtml.EndTagToken && skipDepth > 0 {
			if tag, _ := z.TagName(); string(tag) == skipTag {
				skipDepth--
			}
		}
	}
}

func handleChromeStartTag(b *render.RegionBatch, z *nethtml.Tokenizer, isStart bool, key string, skipTag *string, skipDepth *int) {
	tag, id, isSlot := inspectChromeTag(z, key)
	if *skipDepth > 0 {
		if isStart && tag == *skipTag {
			*skipDepth++
		}
		return
	}
	if isSlot {
		if isStart {
			*skipTag, *skipDepth = tag, 1
		}
		return
	}
	if id != "" {
		render.ReserveID(b.Context(0), id)
	}
}

func inspectChromeTag(z *nethtml.Tokenizer, key string) (tag, id string, isSlot bool) {
	rawTag, more := z.TagName()
	tag = string(rawTag)
	for more {
		k, v, next := z.TagAttr()
		more = next
		ks := string(k)
		if id == "" && ks == "id" {
			id = string(v)
		}
		if !isSlot && isMaterializedSlotAttr(ks, string(v), key) {
			isSlot = true
		}
	}
	return tag, id, isSlot
}

func isMaterializedSlotAttr(attr, val, key string) bool {
	switch attr {
	case "data-cui-layout-slot":
		return val == key
	case "data-cui-outlet":
		return strings.HasPrefix(val, key+"#")
	case "data-cui-area":
		return strings.HasPrefix(val, key+"~")
	case "data-cui-loading":
		return val == key || strings.HasPrefix(val, key+"#") || strings.HasPrefix(val, key+"~")
	default:
		return false
	}
}

func settleLayerFills(fills *fillSet, settles []func(render.HTML) render.HTML) {
	if fills == nil {
		return
	}
	for addr, tf := range fills.entries {
		if !strings.Contains(string(tf.html), "gofastr-idref-") {
			continue
		}
		cur := tf.html
		for _, s := range settles {
			cur = s(cur)
		}
		tf.html = cur
		fills.entries[addr] = tf
	}
}

func writeContainedAreaNode(ctx context.Context, fn func(ctx context.Context, m Match) render.Node, m Match, w *render.Buf) {
	mark := w.Len()
	defer func() {
		if r := recover(); r != nil {
			w.Truncate(mark)
			renderdiag.Report(ctx, "layout area", fn, r)
		}
	}()
	if n := fn(ctx, m); n != nil {
		n.RenderTo(w)
	}
}

func (a *App) canRenderNodePage(screen *Screen, chain []LayoutLayer) bool {
	if screen.Type != ScreenPage || screen.ownStyle != nil {
		return false
	}
	if len(chain) != 1 || chain[0].Layout == nil || chain[0].Layout.nodeBuild == nil {
		return false
	}
	l := chain[0].Layout
	return l.spec == nil || len(l.spec.Outlets) == 0
}

func (a *App) tryRenderNodePage(ctx context.Context, path string, screen *Screen, params map[string]string) (RenderResult, bool, error) {
	if screen.Type != ScreenPage {
		return RenderResult{}, false, nil
	}
	chain := resolveChainKeys(a.Router.layoutChainFor(screen), params)
	if !a.canRenderNodePage(screen, chain) {
		return RenderResult{}, false, nil
	}
	if _, ok := MatchFromContext(ctx); !ok {
		ctx = WithMatch(ctx, newMatch(screen.Path, path, params))
	}
	validateFills(screen, chain)
	validateRequires(screen)

	ctx, decision, guards, shortRes, stop, err := a.runNodePolicyAndGuards(ctx, screen, path, chain)
	if err != nil || stop {
		return shortRes, true, err
	}
	ctx, comp, err := a.prepareNodeComponent(ctx, path, screen, params, decision)
	if err != nil {
		return RenderResult{}, true, err
	}
	return a.streamNodeDocument(ctx, path, screen, params, chain, comp, decision, guards)
}

func (a *App) runNodePolicyAndGuards(ctx context.Context, screen *Screen, path string, chain []LayoutLayer) (context.Context, Decision, regionGuards, RenderResult, bool, error) {
	ctx, phase := runPolicyPhase(ctx, screen, path, chain)
	if phase.err != nil {
		return ctx, Decision{}, nil, RenderResult{}, true, phase.err
	}
	switch phase.decision.Kind {
	case DecisionRedirect:
		return ctx, phase.decision, nil, RenderResult{Kind: DecisionRedirect, URL: phase.decision.URL}, true, nil
	case DecisionBlock:
		d := phase.decision
		return ctx, d, nil, RenderResult{Kind: DecisionBlock, Status: d.Status, Reason: d.Reason, Params: d.Params}, true, nil
	}
	if phase.redirect.Kind == DecisionRedirect {
		return ctx, phase.decision, nil, RenderResult{Kind: DecisionRedirect, URL: phase.redirect.URL}, true, nil
	}
	return ctx, phase.decision, phase.guards, RenderResult{}, false, nil
}

func (a *App) prepareNodeComponent(ctx context.Context, path string, screen *Screen, params map[string]string, decision Decision) (context.Context, component.Component, error) {
	comp := screen.newInstance()
	if decision.Kind == DecisionRenderAlt && decision.AltFactory != nil {
		comp = decision.AltFactory()
		RefuseRetiredScreenMethods("screen "+screen.Path+" RenderAlt", comp)
	}
	if len(params) > 0 {
		if ps, ok := comp.(ParamSetter); ok {
			ps.SetParams(params)
		}
	}
	if err := a.injectComponent(comp, path); err != nil {
		return ctx, nil, err
	}
	ctx = withResolvePhase(ctx, resolvePhaseLoad)
	if loader, ok := comp.(ScreenLoader); ok {
		if err := safeScreenLoad(loader, ctx); err != nil {
			if pe := resolverPageError(ctx, path); pe != nil {
				return ctx, nil, pe
			}
			return ctx, nil, fmt.Errorf("app: load failed for %q: %w", path, err)
		}
	}
	if pe := resolverPageError(ctx, path); pe != nil {
		return ctx, nil, pe
	}
	return withResolvePhase(ctx, resolvePhaseRegion), comp, nil
}

func (a *App) resolveNodeDocMeta(ctx context.Context, path string, screen *Screen, chain []LayoutLayer, comp component.Component, decision Decision) (context.Context, string, string, string, string, []string) {
	lang := a.docLangFor(ctx, path, comp)
	skip := a.SkipLabelFor(ctx, path)
	vtKinds := chainVTKinds(chain)
	ctx = withDocShell(ctx, lang, skip, strings.Join(vtKinds, " "))
	effectiveTitle := registeredTitle(screen, decision.Kind)
	if titler, ok := comp.(ScreenTitler); ok {
		if t := SafeScreenTitle(ctx, titler); t != "" {
			effectiveTitle = t
		}
	}
	titleText := a.Name
	if effectiveTitle != "" {
		titleText = effectiveTitle
		if suffix := " — " + a.Name; !strings.HasSuffix(titleText, suffix) {
			titleText += suffix
		}
	}
	return ctx, lang, skip, titleText, effectiveTitle, vtKinds
}

func (a *App) streamNodeDocument(
	ctx context.Context,
	path string,
	screen *Screen,
	params map[string]string,
	chain []LayoutLayer,
	comp component.Component,
	decision Decision,
	guards regionGuards,
) (RenderResult, bool, error) {
	ctx, lang, skip, titleText, effectiveTitle, vtKinds := a.resolveNodeDocMeta(ctx, path, screen, chain, comp, decision)
	markChainArea(ctx, chain)
	seedRouteValues(ctx, path, screen.Path, effectiveTitle, params, requestQuery(ctx))

	l := chain[0].Layout
	key := chain[0].Key()
	groupPrefix := chain[0].GroupPrefix
	article := isArticle(screen, comp)

	w := render.AcquireBuf(24 << 10)
	handedOver := false
	defer func() {
		if !handedOver {
			render.ReleaseBuf(w)
		}
	}()

	writeDocShellHeadBuf(w, lang, vtKinds, titleText, skip)
	writeScreenGroupOpen(w, groupPrefix)
	writeNodeLayoutOpen(w, ctx, l, key)
	bodyStart := w.Len()

	st := &primaryStreamState{
		ctx:     ctx,
		comp:    comp,
		docBuf:  w,
		article: article,
	}
	tree := &LayoutTree{
		ctx:        ctx,
		layer:      0,
		key:        key,
		layoutName: l.Name,
		layout:     l,
		spec:       l.spec,
		outermost:  true,
		guards:     guards,
	}
	tree.primaryStream = func(out *render.Buf) {
		st.write(tree, out)
	}
	var excl [][2]int
	tree.chromeExcl, tree.chromeBuf = &excl, w
	cb := render.NewRegionBatch(layoutChromeCtx(ctx, key), 1)
	settled := false
	defer func() {
		if !settled {
			settleChromeBatch(cb, w, bodyStart, tree, excl, nil)
		}
		tree.chromeExcl, tree.chromeBuf, tree.pendingAreas, tree.usedMaterializedSlot = nil, nil, nil, false
	}()
	if layoutErr := runContainedNodeBuild(cb.Context(0), l.nodeBuild, tree, w); layoutErr != nil {
		return RenderResult{}, true, screenRenderPanicError(path, layoutErr)
	}
	if st.renderErr != nil {
		return RenderResult{}, true, screenRenderPanicError(path, st.renderErr)
	}
	if invErr := checkNodeBuildInventory(l, key, w.Bytes()[bodyStart:], st.calls, st.hasStreamed, st.primStart-bodyStart, st.primEnd-bodyStart, tree.primaryCaptured); invErr != nil {
		return RenderResult{}, true, invErr
	}
	settleChromeBatch(cb, w, bodyStart, tree, excl, nil)
	settled = true
	writeDocShellClose(w, groupPrefix)

	out := RenderResult{
		doc:              w,
		Title:            effectiveTitle,
		DocumentLanguage: lang,
		Component:        comp,
		Transition:       chainTransitionPick(ctx, chain),
		Kind:             DecisionAllow,
	}
	if decision.Kind == DecisionRenderAlt {
		out.Kind = DecisionRenderAlt
	}
	handedOver = true
	return out, true, nil
}

type primaryStreamState struct {
	ctx         context.Context
	comp        component.Component
	docBuf      *render.Buf
	article     bool
	calls       int
	primStart   int
	primEnd     int
	hasStreamed bool
	renderErr   error
}

func (st *primaryStreamState) write(tree *LayoutTree, out *render.Buf) {
	st.calls++
	if st.calls > 1 {
		return
	}
	start := out.Len()
	if st.article {
		out.WriteString("<article>")
	}
	if err := renderScreenToBuf(st.ctx, st.comp, out); err != nil {
		st.renderErr = err
		return
	}
	if st.article {
		out.WriteString("</article>")
	}
	if out == st.docBuf {
		st.primStart = start
		st.primEnd = out.Len()
		st.hasStreamed = true
		return
	}
	tree.primaryCaptured = render.HTML(out.Bytes()[start:])
}

func writeScreenGroupOpen(w *render.Buf, groupPrefix string) {
	if groupPrefix == "" {
		return
	}
	w.WriteString(`<div class="cui-screen-group"`)
	w.WriteAttr("data-cui-screen-group", groupPrefix)
	w.PutByte('>')
}

func writeDocShellClose(w *render.Buf, groupPrefix string) {
	w.WriteString("</div>")
	if groupPrefix != "" {
		w.WriteString("</div>")
	}
	w.WriteString("</body></html>")
}

func checkNodeBuildInventory(l *Layout, key string, body []byte, primaryCalls int, hasStreamed bool, primStart, primEnd int, primaryCaptured render.HTML) error {
	if err := checkInventoryCounts(l, key, 0, func(needle string) int {
		nb := []byte(needle)
		if hasStreamed && primStart >= 0 && primEnd >= primStart && primEnd <= len(body) {
			return bytes.Count(body[:primStart], nb) + bytes.Count(body[primEnd:], nb)
		}
		return bytes.Count(body, nb) - strings.Count(string(primaryCaptured), needle)
	}); err != nil {
		return err
	}
	if l.spec != nil && primaryCalls != 1 {
		return fmt.Errorf("app: layout %q (layer key %q): the build placed its primary slot %d times, want exactly 1", l.Name, render.Escape(key), primaryCalls)
	}
	return nil
}

func writeNodeLayoutOpen(w *render.Buf, ctx context.Context, l *Layout, key string) {
	attrs := html.Attrs{}
	if l.Name != "" {
		attrs["class"] = "layout-" + l.Name
		attrs["data-cui-layout"] = l.Name
	}
	if key != "" {
		attrs["data-cui-layout-key"] = key
	}
	if l.spec != nil && l.spec.Style != nil {
		attrs["data-cui-scope"] = l.spec.Style.OwnedSheet().Name()
	}
	if l.vtSheet != "" {
		attrs["data-cui-comp"] = l.vtSheet
	}
	for k, v := range docShellAttrs(ctx) {
		attrs[k] = v
	}
	w.WriteString("<div")
	w.WriteAttrs(attrs)
	w.PutByte('>')
}

func renderScreenToBuf(ctx context.Context, comp component.Component, w *render.Buf) (err error) {
	mark := w.Len()
	defer func() {
		if r := recover(); r != nil {
			w.Truncate(mark)
			err = fmt.Errorf("component render panic: ErrorBoundary.RenderError: %s", textsafe.Recovered(r))
		}
	}()
	err = component.SafeRenderTo(ctx, comp, w)
	if err != nil {
		if _, ok := comp.(component.ErrorBoundary); ok {
			return nil
		}
	}
	return err
}

func runContainedNodeBuild(ctx context.Context, build NodeLayoutFunc, t *LayoutTree, w *render.Buf) (err error) {
	mark := w.Len()
	defer func() {
		if r := recover(); r != nil {
			w.Truncate(mark)
			renderdiag.Report(ctx, "layout build", build, r)
			err = fmt.Errorf("layout build panic: %s", textsafe.Recovered(r))
		}
	}()
	if n := build(ctx, t); n != nil {
		n.RenderTo(w)
	}
	return nil
}

func writeDocShellHeadBuf(w *render.Buf, lang string, vtKinds []string, titleText, skip string) {
	w.WriteString(`<!DOCTYPE html><html dir="`)
	w.WriteEscaped(i18n.Dir(lang))
	if len(vtKinds) > 0 {
		w.WriteString(`" data-cui-vt-kinds="`)
		w.WriteEscaped(strings.Join(vtKinds, " "))
	}
	w.WriteString(`" lang="`)
	w.WriteEscaped(lang)
	w.WriteString(`"><head><meta charset="UTF-8"><meta content="width=device-width, initial-scale=1.0" name="viewport"><meta content="scale" name="text-scale"><title>`)
	w.WriteEscaped(titleText)
	w.WriteString(`</title></head><body><a class="skip-link" data-skip-link="" href="#main-content">`)
	w.WriteEscaped(skip)
	w.WriteString(`</a><div aria-atomic="true" aria-live="polite" class="cui-visually-hidden" id="cui-route-announce" role="status"></div>`)
}
