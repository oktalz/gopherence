package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func gotoAs(d *deps, who, body string) {
	req := httptest.NewRequest(http.MethodPost, "/api/slide/goto", strings.NewReader(body))
	req.Header.Set("X-Who", who)
	d.gotoSlide(httptest.NewRecorder(), req)
}

func currentAs(d *deps, who string) string {
	req := httptest.NewRequest(http.MethodGet, "/api/slide/current", nil)
	req.Header.Set("X-Who", who)
	rec := httptest.NewRecorder()
	d.slideCurrentState(rec, req)
	return rec.Body.String()
}

func TestSlideGoto_UniqueSessionsDoNotMoveEachOther(t *testing.T) {
	d, _ := wsDeps(t, "X-Who")
	ana, bob := make(chan []byte, 4), make(chan []byte, 4)
	d.slideSubs = map[chan []byte]string{ana: "h:ana", bob: "h:bob"}
	d.lastSlideEv = map[string]*SlideEvent{}

	gotoAs(d, "ana", `{"index":3,"from":"tab1"}`)

	select {
	case f := <-ana:
		if !strings.Contains(string(f), `"index":3`) || !strings.Contains(string(f), `"from":"tab1"`) {
			t.Errorf("ana's own tabs got %s", f)
		}
	default:
		t.Error("ana's own tabs got no event")
	}
	select {
	case f := <-bob:
		t.Errorf("bob was moved by ana: %s", f)
	default:
	}
	if got := currentAs(d, "ana"); !strings.Contains(got, `"slide":3`) {
		t.Errorf("ana's position = %s", got)
	}
	if got := currentAs(d, "bob"); !strings.Contains(got, `"slide":0`) {
		t.Errorf("bob's position = %s", got)
	}
}

func TestSlideGoto_SharedDeckMovesEverybody(t *testing.T) {
	d, _ := placeholderDeps(t)
	sub := make(chan []byte, 4)
	d.slideSubs = map[chan []byte]string{sub: d.slideScope(httptest.NewRequest(http.MethodGet, "/", nil))}
	d.lastSlideEv = map[string]*SlideEvent{}

	gotoAs(d, "ana", `{"index":2}`)

	select {
	case f := <-sub:
		if !strings.Contains(string(f), `"index":2`) {
			t.Errorf("got %s", f)
		}
	default:
		t.Error("a shared deck must still broadcast positions")
	}
}
