package apply

import (
	"strings"
	"testing"
	"time"
)

func TestPendingStoreTTL(t *testing.T) {
	s := NewPendingStore(50*time.Millisecond, 4)
	p := &Pending{RawQuery: "q1", Database: "db"}
	s.Put(p)
	if _, ok := s.Get("q1"); !ok {
		t.Fatal("刚存入应命中")
	}
	time.Sleep(60 * time.Millisecond)
	if _, ok := s.Get("q1"); ok {
		t.Fatal("过期后不应命中")
	}
	if s.Len() != 0 {
		t.Fatalf("过期条目应被清除，剩 %d", s.Len())
	}
}

func TestPendingStoreMaxEvictOldest(t *testing.T) {
	s := NewPendingStore(time.Minute, 2)
	s.Put(&Pending{RawQuery: "q1"})
	time.Sleep(2 * time.Millisecond)
	s.Put(&Pending{RawQuery: "q2"})
	time.Sleep(2 * time.Millisecond)
	s.Put(&Pending{RawQuery: "q3"})
	if s.Len() != 2 {
		t.Fatalf("应淘汰到容量上限 2，实际 %d", s.Len())
	}
	if _, ok := s.Get("q1"); ok {
		t.Fatal("最旧的 q1 应被淘汰")
	}
	if _, ok := s.Get("q2"); !ok {
		t.Fatal("q2 应保留")
	}
	if _, ok := s.Get("q3"); !ok {
		t.Fatal("q3 应保留")
	}
}

func TestPendingStoreDeleteAndExactKey(t *testing.T) {
	s := NewPendingStore(time.Minute, 4)
	s.Put(&Pending{RawQuery: "/apply#desc UPDATE t SET a=1;"})
	// 指纹是逐字全文：改一个字符不应命中。
	if _, ok := s.Get("/apply#desc UPDATE t SET a=1 ;"); ok {
		t.Fatal("改了空白不应命中")
	}
	if _, ok := s.Get("/apply#desc UPDATE t SET a=1;"); !ok {
		t.Fatal("逐字相同应命中")
	}
	s.Delete("/apply#desc UPDATE t SET a=1;")
	if _, ok := s.Get("/apply#desc UPDATE t SET a=1;"); ok {
		t.Fatal("删除后不应命中")
	}
}

func TestPendingStoreConcurrent(t *testing.T) {
	s := NewPendingStore(time.Minute, 64)
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func(i int) {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 100; j++ {
				key := strings.Repeat("q", 1) + string(rune('a'+i)) + string(rune(j))
				s.Put(&Pending{RawQuery: key})
				s.Get(key)
				s.Delete(key)
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}
