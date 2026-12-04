package diskqueue

import (
	"bytes"
	"fmt"
	"testing"
)

func TestFIFOAndReopen(t *testing.T) {
	dir := t.TempDir()
	q, err := Open(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if err := q.Push("/ingest/v1/logs", []byte(fmt.Sprintf("payload-%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	// Consume two, then "restart".
	for i := 0; i < 2; i++ {
		tag, data, ok, err := q.Peek()
		if err != nil || !ok || tag != "/ingest/v1/logs" || string(data) != fmt.Sprintf("payload-%d", i) {
			t.Fatalf("peek %d = %q %q %v %v", i, tag, data, ok, err)
		}
		q.Ack()
	}
	q.Close()

	q2, err := Open(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer q2.Close()
	for i := 2; i < 5; i++ {
		_, data, ok, _ := q2.Peek()
		if !ok || string(data) != fmt.Sprintf("payload-%d", i) {
			t.Fatalf("after reopen %d = %q %v", i, data, ok)
		}
		q2.Ack()
	}
	if _, _, ok, _ := q2.Peek(); ok {
		t.Error("queue should be empty")
	}
}

func TestCapDropsOldestSegments(t *testing.T) {
	q, _ := Open(t.TempDir(), 40<<20)
	defer q.Close()
	big := bytes.Repeat([]byte("x"), 1<<20)
	for i := 0; i < 80; i++ { // 80 MB into a 40 MB queue
		big[0] = byte(i)
		if err := q.Push("t", big); err != nil {
			t.Fatal(err)
		}
	}
	if q.Bytes() > 40<<20+segmentSize {
		t.Errorf("queue holds %d bytes", q.Bytes())
	}
	if q.Dropped() == 0 {
		t.Error("nothing dropped")
	}
	_, data, ok, _ := q.Peek()
	if !ok || data[0] < 20 {
		t.Errorf("oldest remaining payload is #%d; old ones should be gone", data[0])
	}
}

func TestTornTailIsSkipped(t *testing.T) {
	dir := t.TempDir()
	q, _ := Open(dir, 1<<20)
	q.Push("t", []byte("good"))
	q.tail.Write([]byte{9, 0, 0, 0, 1, 2}) // a torn record
	q.Close()
	q2, _ := Open(dir, 1<<20)
	defer q2.Close()
	_, data, ok, _ := q2.Peek()
	if !ok || string(data) != "good" {
		t.Fatalf("first = %q %v", data, ok)
	}
	q2.Ack()
	q2.Push("t", []byte("after")) // goes to a new segment
	_, data, ok, _ = q2.Peek()
	if !ok || string(data) != "after" {
		t.Errorf("after torn record = %q %v", data, ok)
	}
}
