package traceview

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestWrite(t *testing.T) {
	raw := `{"id":"a","service":"web","name":"GET /cart","start":"2026-12-31T10:00:00Z","duration_ms":640,"status":502,"failed":true,
"finding":{"text":"api failed when it asked payments.example: no answer."},
"shares":[{"name":"shop-db","type":"database","duration_ms":474,"percent":74.1,"steps":6},{"name":"web","type":"app","duration_ms":166,"percent":25.9,"steps":1}],
"steps":[{"id":"1","service":"web","type":"visit","label":"GET /cart","start_ms":0,"duration_ms":640,"failed":true},
{"id":"2","parent":"1","service":"web","type":"app","label":"GET /cart","start_ms":0.4,"duration_ms":630},
{"id":"3","parent":"2","service":"web","type":"app","label":"middleware - session","start_ms":1,"duration_ms":600,"minor":true},`
	for i := range 6 {
		raw += fmt.Sprintf(`{"id":"q%d","parent":"3","service":"web","type":"database","target":"shop-db","label":"SELECT\n price","start_ms":%d,"duration_ms":10},`, i, 10+i*10)
	}
	raw += `{"id":"9","parent":"3","service":"web","type":"outside","target":"payments.example","label":"POST payments.example/charges\u001b[31m","start_ms":90,"duration_ms":500,"failed":true,"message":"no answer"}]}`
	var tr Trace
	if err := json.Unmarshal([]byte(raw), &tr); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	Write(&b, tr, false, 100)
	const want = `GET /cart to web took 640 ms, answered 502, failed, at 2026-12-31 10:00:00 UTC
api failed when it asked payments.example: no answer.

Where the time went:
     474 ms   74%  shop-db  6 queries
     166 ms   26%  web, its own work

Step by step, with when each began and how long it took:
     0.0 ms    640 ms  GET /cart  FAILED
     0.4 ms    630 ms    web: GET /cart
      10 ms     60 ms      6 times shop-db: SELECT price
      90 ms    500 ms      web asked POST payments.example/charges [31m  FAILED: no answer
Without 1 step of the app's framework.
`
	if b.String() != want {
		t.Errorf("got\n%s\nwant\n%s", b.String(), want)
	}
	b.Reset()
	Write(&b, tr, true, 2)
	if got := b.String(); !strings.Contains(got, "… and more: 10 steps in all") || strings.Contains(got, "session") {
		t.Errorf("two lines:\n%s", got)
	}
}
