package pdf

// End-to-end check of the editor's action timeline (ui/static/timeline.js):
// the schedule it draws, drag-to-retime (start mode follows the drop point),
// edge-drag duration, moving an action to another click step, the playhead
// preview on the canvas, Add and Delete. Uses the first slide with at least
// two elements; saving is stubbed so the deck on disk is untouched.
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestTimelineVerify -v

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestTimelineVerify(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	b, err := launchBrowser(ctx, "")
	if err != nil {
		t.Fatalf("launch chrome: %v", err)
	}
	defer b.Close()
	targetID, sid, err := b.newPage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer b.closePage(targetID)
	for _, c := range []struct {
		m string
		p map[string]any
	}{
		{"Page.enable", nil},
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": 1600, "height": 960, "deviceScaleFactor": 1, "mobile": false}},
		{"Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `try {
			localStorage.setItem('slides.email', 'verify@example.com');
			localStorage.setItem('slides:editor:paneTab', 'timeline');
			localStorage.setItem('slides:editor:notesCollapsed', '0');
			localStorage.setItem('slides:editor:notesH', '300');
			localStorage.setItem('slides.showEndState', '0');
			window.__errs = [];
			addEventListener('error', e => window.__errs.push(String(e.error && e.error.stack || e.message)));
		} catch {}`}},
		{"Page.navigate", map[string]any{"url": base + "/editor"}},
	} {
		if _, err := b.cdp.call(ctx, sid, c.m, c.p); err != nil {
			t.Fatalf("%s: %v", c.m, err)
		}
	}
	eval := func(expr string) string {
		t.Helper()
		v, err := cdpEval(ctx, b, sid, expr)
		if err != nil {
			t.Fatalf("eval: %v", err)
		}
		return v
	}
	deadline := time.Now().Add(30 * time.Second)
	for eval(`(() => { try { return !!state.currentSlide && !!window.Timeline; } catch { return false; } })()`) != "true" {
		if time.Now().After(deadline) {
			t.Fatal("editor did not boot")
		}
		time.Sleep(200 * time.Millisecond)
	}
	// Find a slide with two top-level elements and stub saving.
	ok := eval(`(async () => {
		window.saveNow = () => {};
		for (const id of state.slideIDs) {
			const sl = await api.slide(id);
			if ((sl.elements || []).length >= 2) { await selectSlide(id); return true; }
		}
		return false;
	})()`)
	if ok != "true" {
		t.Skip("no slide with two elements in this deck")
	}
	time.Sleep(500 * time.Millisecond)

	out := eval(`(() => {
		const r = {};
		const sl = state.currentSlide;
		const A = sl.elements[0].id, B = sl.elements[1].id;
		sl.actions = [
			{ target: A, trigger: 'click', type: 'fade-in', duration: 500 },
			{ target: B, trigger: 'after-previous', type: 'fade-in', duration: 1000 },
			{ target: A, trigger: 'click', to: { position: { x: 100, y: 100 } }, duration: 500 },
		];
		renderCanvas(); Timeline.render();
		const S = Timeline.computeSchedule(sl.actions);
		r.sched = { groups: S.groups.length, bStart: S.items[1].start, bEnd: S.items[1].end, g2: S.groups[1].end };
		r.dom = { bars: document.querySelectorAll('#tl-tracks .tl-bar').length, links: document.querySelectorAll('#tl-tracks .tl-link.after').length };

		const sc = timelineState.pxPerMs;
		const bar = i => document.querySelector('#tl-tracks .tl-bar[data-i="' + i + '"]');
		const drag = (el, dx) => {
			const bx = el.getBoundingClientRect();
			const x = Math.round(bx.left + Math.min(10, bx.width / 2)), y = Math.round(bx.top + bx.height / 2);
			el.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, button: 0, clientX: x, clientY: y }));
			document.dispatchEvent(new MouseEvent('mousemove', { bubbles: true, clientX: Math.round(x + dx), clientY: y }));
			document.dispatchEvent(new MouseEvent('mouseup', { bubbles: true, clientX: Math.round(x + dx), clientY: y }));
		};

		// B ends up overlapping A: becomes "with previous", delay 100 ms.
		drag(bar(1), -400 * sc);
		r.retime = { trig: sl.actions[1].trigger, delay: sl.actions[1].delay || 0 };
		// Past A's end again: back to "after previous".
		drag(bar(1), 700 * sc);
		r.retime2 = { trig: sl.actions[1].trigger, delay: sl.actions[1].delay || 0 };

		// Edge-drag A's duration +500 ms.
		const grip = bar(0).querySelector('.tl-grip');
		drag(grip, 500 * sc);
		r.dur = sl.actions[0].duration;

		// Move B into click 2.
		const S2 = timelineState._S;
		const g2 = S2.groups[1];
		const tracks = document.getElementById('tl-tracks').getBoundingClientRect();
		const bb = bar(1).getBoundingClientRect();
		drag(bar(1), (tracks.left + g2.x + 2) - (bb.left + Math.min(10, bb.width / 2)));
		const S3 = Timeline.computeSchedule(sl.actions);
		r.moved = { order: sl.actions.map(a => a.target === A ? 'A' : 'B').join(''), lastTrig: sl.actions[2].trigger, groups: S3.groups.length,
			inG2: S3.groups[1].items.some(it => it.a.target === B) };

		// Playhead halfway through click 1: A is mid fade-in.
		const ruler = document.getElementById('tl-ruler').getBoundingClientRect();
		const S4 = timelineState._S, g1 = S4.groups[0];
		const at = x => {
			const ru = document.getElementById('tl-ruler');
			ru.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, button: 0, clientX: Math.round(ruler.left + x) }));
			document.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }));
		};
		at(g1.x + g1.end * sc / 2);
		const nodeA = () => document.querySelector('#canvas-scaler .el[data-id="' + A + '"]');
		r.mid = { ph: timelineState.playhead && timelineState.playhead.g, op: parseFloat(nodeA().style.opacity), vis: nodeA().style.visibility };
		at(5); // Start column: back to editing the start, everything shown as authored.
		r.start = { none: timelineState.playhead === null, vis: nodeA().style.visibility, edit: !document.querySelector('#canvas-area.moment-mode') };
		// Esc: back to editing the start state, canvas restored.
		for (let k = 0; k < 2 && timelineState.playhead; k++) {
			document.getElementById('timeline-body').dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
		}
		r.reset = { ph: timelineState.playhead, vis: nodeA().style.visibility, op: nodeA().style.opacity };

		// Add with B selected and no playhead: a new click step.
		selectOnly(B, { skipGroup: true }); renderCanvas(); Timeline.render();
		document.querySelector('#tl-head [data-tl-add="fade-out"]').click();
		const S5 = Timeline.computeSchedule(sl.actions);
		r.add = { n: sl.actions.length, groups: S5.groups.length, selIsNew: timelineState.sel === sl.actions[sl.actions.length - 1], trig: sl.actions[sl.actions.length - 1].trigger };
		// Delete it from the keyboard.
		document.getElementById('timeline-body').dispatchEvent(new KeyboardEvent('keydown', { key: 'Delete', bubbles: true }));
		r.del = { n: sl.actions.length, elementsLeft: sl.elements.length };

		// Click in a row: a selected, not-yet-animated element gets a row;
		// clicking 0.5 s into Click 1 adds the effect right there.
		sl.actions = [{ target: A, trigger: 'click', type: 'fade-in', duration: 1000 }];
		timelineState.playhead = null; timelineState.sel = null;
		selectOnly(B, { skipGroup: true }); renderCanvas(); Timeline.render();
		r.pending = document.querySelectorAll('#tl-scroll .tl-label.pending').length;
		{
			const S = timelineState._S, g = S.groups[0];
			const tb = document.getElementById('tl-tracks').getBoundingClientRect();
			const x = Math.round(tb.left + g.x + 500 * timelineState.pxPerMs), y = Math.round(tb.top + 1.5 * 28);
			document.getElementById('tl-tracks').dispatchEvent(new MouseEvent('mousedown', { bubbles: true, button: 0, clientX: x, clientY: y }));
			const pop = document.getElementById('tl-pop');
			r.pop = !!pop && pop.textContent.includes('Click 1 at 0.5s');
			if (pop) pop.querySelector('button[data-k="fade-in"]').click();
			const b = sl.actions[1] || {};
			r.rowAdd = { n: sl.actions.length, target: b.target === B, trig: b.trigger, delay: b.delay || 0, popGone: !document.getElementById('tl-pop'), pending: document.querySelectorAll('#tl-scroll .tl-label.pending').length };
		}

		// Moment editing: with the playhead on "next click", dragging A on the
		// canvas creates a Move to where it was dropped; A's start position
		// is untouched. A second drag edits the same Move.
		sl.actions = []; timelineState.sel = null; timelineState.playhead = { g: 0, t: 0 };
		selectOnly(null); renderCanvas(); Timeline.render();
		{
			const elA = sl.elements[0];
			const base = { x: elA.position.x, y: elA.position.y };
			const dragEl = (dx, dy) => {
				const n = document.querySelector('#canvas-scaler .el[data-id="' + A + '"]');
				const bx = n.getBoundingClientRect();
				const x = Math.round(bx.left + 5), y = Math.round(bx.top + 5);
				n.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, button: 0, clientX: x, clientY: y }));
				document.dispatchEvent(new MouseEvent('mousemove', { bubbles: true, altKey: true, clientX: x + dx, clientY: y + dy }));
				document.dispatchEvent(new MouseEvent('mousemove', { bubbles: true, altKey: true, clientX: x + dx, clientY: y + dy }));
				document.dispatchEvent(new MouseEvent('mouseup', { bubbles: true, clientX: x + dx, clientY: y + dy }));
				flushRenderCanvasRAF();
			};
			const banner = !document.getElementById('moment-banner').hidden;
			dragEl(50, 30);
			const a1 = sl.actions[0] || {};
			const want = { x: Math.round(base.x + 50 / state.scale), y: Math.round(base.y + 30 / state.scale) };
			const p1 = a1.to && a1.to.position;
			const nodeAt = document.querySelector('#canvas-scaler .el[data-id="' + A + '"]');
			r.moment = {
				banner,
				n: sl.actions.length, trig: a1.trigger,
				dest: !!p1 && Math.abs(p1.x - want.x) <= 1 && Math.abs(p1.y - want.y) <= 1,
				baseKept: elA.position.x === base.x && elA.position.y === base.y,
				ph: timelineState.playhead,
				shown: Math.abs(parseFloat(nodeAt.style.left) - p1.x) <= 1,
			};
			// Two mousedowns this close together read as a double-click (text edit).
			lastClick = { id: null, t: 0, wasSelected: false };
			dragEl(20, 0);
			r.moment2 = { n: sl.actions.length, dx: (sl.actions[0].to.position.x - p1.x), baseKept: elA.position.x === base.x };
			// Clicking the bar puts the playhead at its end.
			Timeline.exitMoment();
			r.moment.exit = timelineState.playhead === null && !document.querySelector('#canvas-area.moment-mode');
			Timeline.render();
			const bar0 = document.querySelector('#tl-tracks .tl-bar[data-i="0"]');
			bar0.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, button: 0, clientX: 1, clientY: 1 }));
			document.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }));
			r.moment2.barPh = timelineState.playhead;
		}

		// The strip shows only the settings an effect has.
		sl.actions = [
			{ target: A, trigger: 'click', type: 'fly-in', direction: 'left', duration: 500 },
			{ target: A, trigger: 'click', to: { position: { x: 10, y: 20 } }, duration: 500 },
		];
		timelineState.playhead = null; renderCanvas(); Timeline.render();
		const has = id => !!document.getElementById(id);
		const pick = i => {
			const b = document.querySelector('#tl-tracks .tl-bar[data-i="' + i + '"]');
			b.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, button: 0, clientX: 1, clientY: 1 }));
			document.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }));
		};
		pick(0);
		r.fields = { flyDir: has('tl-dir'), flyXY: has('tl-px') };
		pick(1);
		r.fields.moveDir = has('tl-dir');
		r.fields.moveXY = has('tl-px') && has('tl-py');
		const px = document.getElementById('tl-px');
		if (px) { px.value = '333'; px.dispatchEvent(new Event('change')); }
		r.fields.x = sl.actions[1].to.position.x;
		r.fields.panelHidden = !document.getElementById('actions-panel'); // the old list is gone
		document.getElementById('btn-actions').click();
		r.fields.actionsOpensTimeline = document.getElementById('notes-pane').dataset.tab === 'timeline';

		sl.actions = []; timelineState.playhead = null; renderCanvas();
		r.errs = window.__errs;
		return JSON.stringify(r);
	})()`)
	t.Log(out)
	var r struct {
		Sched struct {
			Groups int     `json:"groups"`
			BStart float64 `json:"bStart"`
			BEnd   float64 `json:"bEnd"`
		} `json:"sched"`
		Dom struct {
			Bars  int `json:"bars"`
			Links int `json:"links"`
		} `json:"dom"`
		Retime, Retime2 struct {
			Trig  string  `json:"trig"`
			Delay float64 `json:"delay"`
		}
		Dur   float64 `json:"dur"`
		Moved struct {
			Order    string `json:"order"`
			LastTrig string `json:"lastTrig"`
			Groups   int    `json:"groups"`
			InG2     bool   `json:"inG2"`
		} `json:"moved"`
		Mid struct {
			Ph  int     `json:"ph"`
			Op  float64 `json:"op"`
			Vis string  `json:"vis"`
		} `json:"mid"`
		Start struct {
			None bool   `json:"none"`
			Vis  string `json:"vis"`
			Edit bool   `json:"edit"`
		} `json:"start"`
		Reset struct {
			Ph  any    `json:"ph"`
			Vis string `json:"vis"`
			Op  string `json:"op"`
		} `json:"reset"`
		Add struct {
			N        int    `json:"n"`
			Groups   int    `json:"groups"`
			SelIsNew bool   `json:"selIsNew"`
			Trig     string `json:"trig"`
		} `json:"add"`
		Del struct {
			N            int `json:"n"`
			ElementsLeft int `json:"elementsLeft"`
		} `json:"del"`
		Pending int  `json:"pending"`
		Pop     bool `json:"pop"`
		RowAdd  struct {
			N       int     `json:"n"`
			Target  bool    `json:"target"`
			Trig    string  `json:"trig"`
			Delay   float64 `json:"delay"`
			PopGone bool    `json:"popGone"`
			Pending int     `json:"pending"`
		} `json:"rowAdd"`
		Moment struct {
			Banner   bool   `json:"banner"`
			N        int    `json:"n"`
			Trig     string `json:"trig"`
			Dest     bool   `json:"dest"`
			BaseKept bool   `json:"baseKept"`
			Ph       struct {
				G int     `json:"g"`
				T float64 `json:"t"`
			} `json:"ph"`
			Shown bool `json:"shown"`
			Exit  bool `json:"exit"`
		} `json:"moment"`
		Moment2 struct {
			N        int     `json:"n"`
			Dx       float64 `json:"dx"`
			BaseKept bool    `json:"baseKept"`
			BarPh    struct {
				G int     `json:"g"`
				T float64 `json:"t"`
			} `json:"barPh"`
		} `json:"moment2"`
		Fields struct {
			FlyDir, FlyXY, MoveDir, MoveXY bool
			X                              int
			PanelHidden                    bool
			ActionsOpensTimeline           bool
		} `json:"fields"`
		Errs []string `json:"errs"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("decode: %v", err)
	}
	check := func(cond bool, what string) {
		t.Helper()
		if !cond {
			t.Errorf("%s: %s", what, out)
		}
	}
	check(r.Sched.Groups == 2 && r.Sched.BStart == 500 && r.Sched.BEnd == 1500, "schedule")
	check(r.Dom.Bars == 3 && r.Dom.Links == 1, "bars / after-link")
	check(r.Retime.Trig == "with-previous" && r.Retime.Delay == 100, "drag onto the batch makes it with-previous")
	check(r.Retime2.Trig == "after-previous" && r.Retime2.Delay == 300, "drag past the batch end makes it after-previous")
	check(r.Dur == 1000, "edge drag sets duration")
	check(r.Moved.Order == "AAB" && r.Moved.InG2 && r.Moved.Groups == 2 && r.Moved.LastTrig != "click", "move to click 2")
	check(r.Mid.Ph == 0 && r.Mid.Op > 0.05 && r.Mid.Op < 0.95, "playhead mid fade")
	check(r.Start.None && r.Start.Vis == "" && r.Start.Edit, "Start column returns to editing the start")
	check(r.Reset.Ph == nil && r.Reset.Vis == "" && (r.Reset.Op == "" || r.Reset.Op == "1"), "esc restores the canvas")
	check(r.Add.N == 4 && r.Add.Groups == 3 && r.Add.SelIsNew && r.Add.Trig == "click", "add as next click")
	check(r.Del.N == 3 && r.Del.ElementsLeft >= 2, "delete removes the action, not the element")
	check(r.Pending == 1 && r.Pop, "selected element gets a row; click opens the menu there")
	check(r.RowAdd.N == 2 && r.RowAdd.Target && r.RowAdd.Trig == "with-previous" && r.RowAdd.Delay == 500 && r.RowAdd.PopGone && r.RowAdd.Pending == 0, "click-in-row adds at that moment")
	check(r.Moment.Banner && r.Moment.N == 1 && r.Moment.Trig == "click" && r.Moment.Dest && r.Moment.BaseKept && r.Moment.Shown &&
		r.Moment.Ph.G == 0 && r.Moment.Ph.T == 500, "drag at a moment creates a Move there, start position kept")
	check(r.Moment2.N == 1 && r.Moment2.Dx > 5 && r.Moment2.BaseKept, "second drag edits the same Move")
	check(r.Moment.Exit, "exit moment")
	check(r.Moment2.BarPh.G == 0 && r.Moment2.BarPh.T == 500, "clicking a bar jumps the playhead to its end")
	check(r.Fields.FlyDir && !r.Fields.FlyXY && !r.Fields.MoveDir && r.Fields.MoveXY && r.Fields.X == 333, "strip shows only the fields an effect has")
	check(r.Fields.PanelHidden && r.Fields.ActionsOpensTimeline, "Actions button opens the timeline; the old list is gone")
	check(len(r.Errs) == 0, "page errors")
}
