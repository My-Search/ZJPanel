package logmap

import (
	"testing"
	"time"
)

func TestSecuritySampleChronology(t *testing.T) {
	s := &Service{ringN: 8, ring: make([]Entry, 8)}
	now := time.Now()
	for _, e := range []Entry{
		{Time: now, Method: "HEAD", Path: "/last"},
		{Time: now.Add(-time.Second), Method: "GET", Path: "/first"},
		{Time: now.Add(-time.Second), Method: "GET", Path: "/second"},
		{Time: now.Add(-6 * time.Minute), Method: "GET", Path: "/old"},
		{Time: now, Method: "POST", Path: "/write"},
	} {
		s.push(e)
	}
	got := s.SecuritySample()
	if len(got) != 3 || got[0].Path != "/first" || got[1].Path != "/second" || got[2].Path != "/last" {
		t.Fatalf("unexpected preview order or methods: %+v", got)
	}
}

func TestSecurityFeedBackpressureAndShutdown(t *testing.T) {
	s := &Service{ringN: 2, ring: make([]Entry, 2), stop: make(chan struct{})}
	ch, remove := s.SubscribeSecurity()
	defer remove()
	defer s.Close()
	for i := range cap(ch) {
		s.push(Entry{Status: i})
	}
	done := make(chan struct{})
	go func() { s.push(Entry{Status: cap(ch)}); close(done) }()
	if s.SecurityBacklog() != cap(ch) {
		t.Fatal("incorrect backlog")
	}
	for i := 0; i <= cap(ch); i++ {
		select {
		case e := <-ch:
			if e.Status != i {
				t.Fatalf("expected item %d got %d", i, e.Status)
			}
		case <-time.After(time.Second):
			t.Fatal("lost security entry")
		}
	}
	<-done
	for range cap(ch) {
		s.push(Entry{})
	}
	done = make(chan struct{})
	go func() { s.push(Entry{}); close(done) }()
	remove()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("unsubscribe did not release producer")
	}
	if s.SecurityBacklog() != 0 {
		t.Fatal("feed leaked")
	}
}
