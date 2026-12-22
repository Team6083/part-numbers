package apitest

import "testing"

func TestCoverageRecorder(t *testing.T) {
	op, ok := matchOperation("GET", "/orgs/6083")
	if !ok || op.Key() != "GET /orgs/{org}" {
		t.Fatalf("matchOperation: %+v %v", op, ok)
	}
	if _, ok := matchOperation("GET", "/nope"); ok {
		t.Fatal("unknown path matched")
	}
	record("GET", "/orgs/6083?x=1", 404)
	covMu.Lock()
	defer covMu.Unlock()
	if !covSeen["GET /orgs/{org}"][404] {
		t.Fatal("status not recorded")
	}
}
