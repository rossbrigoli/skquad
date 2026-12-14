package domain

import "testing"

// Helpers split out of ClassifyToolEvents, ToolEventStorable and
// jsonbEscapesOK for S-422 (Sonar cognitive complexity).

func TestScanToolEventsAndCountToolCalls(t *testing.T) {
	start := 1
	notStart := 2
	events := []ToolEventMark{
		{Seq: 0, Kind: ToolEventOpen},
		{Seq: 1, Kind: ToolEventStart},
		{Seq: 2, Kind: ToolEventCall, StartSeq: &start},
		{Seq: 3, Kind: ToolEventStart}, // abandoned
		{Seq: 4, Kind: ToolEventCall, StartSeq: &notStart},
		{Seq: 7, Kind: ToolEventClose},
		{Seq: 6, Kind: ToolEventClose},
		{Seq: ToolEventsSeqCap + 1, Kind: ToolEventCall},
	}
	scan := scanToolEvents(events)
	if !scan.hasOpen || scan.closeEv == nil || scan.closeEv.Seq != 6 || scan.highest != ToolEventsSeqCap+1 {
		t.Fatalf("scan = %+v", scan)
	}
	var v ToolEventsVerdict
	if !countToolCalls(&v, events, scan.kinds) {
		t.Fatal("a call above the cap was stored: want pastCapStored")
	}
	if v.Calls != 2 || v.Invalid != 1 || v.Abandoned != 1 {
		t.Fatalf("calls=%d invalid=%d abandoned=%d, want 2 1 1", v.Calls, v.Invalid, v.Abandoned)
	}
}

func TestToolEventShapeAndValues(t *testing.T) {
	one, neg := 1, -1
	ok := &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, ParentSeq: &one, StartSeq: &one}
	if !toolEventShapeOK(ok) || !toolEventValuesOK(ok) {
		t.Fatal("valid call rejected")
	}
	startWithStartSeq := &ToolEvent{Seq: 2, Kind: ToolEventStart, Origin: ToolEventOriginTask, StartSeq: &one}
	if toolEventShapeOK(startWithStartSeq) {
		t.Fatal("start_seq on a start accepted")
	}
	negDuration := &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, DurationMS: &neg}
	if toolEventValuesOK(negDuration) {
		t.Fatal("negative duration accepted")
	}
	arrayFields := &ToolEvent{Seq: 2, Kind: ToolEventCall, Origin: ToolEventOriginTask, Fields: []byte(`[]`)}
	if toolEventValuesOK(arrayFields) {
		t.Fatal("non-object fields accepted")
	}
}

func TestJSONBUnicodeEscapeSpan(t *testing.T) {
	const bs = "\\"
	cases := []struct {
		doc string
		n   int
		ok  bool
	}{
		{bs + "u0041", 5, true},
		{bs + "ud83d" + bs + "ude00", 11, true},
		{`\u0000`, 0, false},
		{`\udc00`, 0, false},
		{bs + "ud83d" + bs + "u0041", 0, false},
		{`\ud83d`, 0, false},
	}
	for _, c := range cases {
		n, ok := jsonbUnicodeEscape([]byte(c.doc), 0)
		if n != c.n || ok != c.ok {
			t.Errorf("jsonbUnicodeEscape(%s) = %d %v, want %d %v", c.doc, n, ok, c.n, c.ok)
		}
	}
}
