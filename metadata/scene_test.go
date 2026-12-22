package metadata

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSceneSource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/xem/allNames":
			fmt.Fprint(w, `{"result":"success","data":{"195721":[{"Shinryaku!? Ika Musume":2},{"Shinryaku! Ika Musume":1}],"79151":[{"Fate Zero":2}]}}`)
		case "/xem/havemap":
			fmt.Fprint(w, `{"result":"success","data":["70668","x"]}`)
		case "/xem/all":
			fmt.Fprint(w, `{"result":"success","data":[{"scene":{"season":1,"episode":1,"absolute":1},"tvdb":{"season":1,"episode":1,"absolute":1}},{"tvdb":{"season":1,"episode":2,"absolute":2}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	src := NewSceneSource(srv.Client(), memCache{}, "test", srv.URL+"/xem/")
	ctx := context.Background()
	names, err := src.Names(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seasons := map[string]int{}
	for _, m := range names {
		if m.TvdbID == 79151 {
			t.Error("Fate/Zero hack not applied")
		}
		seasons[m.Title] = *m.SceneSeason
	}
	if seasons["Shinryaku!? Ika Musume"] != 2 {
		t.Errorf("xem name seasons %v", seasons)
	}
	if ids, err := src.XemShows(ctx); err != nil || !ids[70668] || len(ids) != 1 {
		t.Errorf("havemap %v %v", ids, err)
	}
	if ms, err := src.XemMappings(ctx, 5); err != nil || len(ms) != 1 {
		t.Errorf("xem all %v %v", ms, err)
	}
}
