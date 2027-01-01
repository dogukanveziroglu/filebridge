package nfsfront

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Many programs have something open at a server that does not answer. Whoever asks about them waits, but hears of the others, and there is one question about each
// of them, however often somebody looks.
func TestLooksBesideASilentServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l looks
		answers := make(chan struct{})
		var mu sync.Mutex
		asked := map[int]int{}
		look := func() (isAll bool, others int, took time.Duration) {
			began := time.Now()
			isAll = l.each([]int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 100, 101}, 3*time.Second, func(pid int) {
				mu.Lock()
				asked[pid]++
				mu.Unlock()
				if pid < 100 {
					<-answers
				}
			})
			mu.Lock()
			defer mu.Unlock()
			return isAll, min(asked[100], asked[101]), time.Since(began)
		}
		for i := range 5 {
			isAll, others, took := look()
			if isAll || others != i+1 || i == 0 && took != 3*time.Second || i > 0 && took > time.Second {
				t.Errorf("look %d: it has everybody: %v, the others %d times, after %v", i, isAll, others, took)
			}
		}
		mu.Lock()
		for pid := 1; pid <= 20; pid++ {
			if asked[pid] != 1 {
				t.Errorf("%d questions about %d have no answer", asked[pid], pid)
			}
		}
		mu.Unlock()
		close(answers)
		synctest.Wait()
		if isAll, _, _ := look(); !isAll || len(l.held) > 0 {
			t.Errorf("when the server is back, a look has everybody: %v, and nobody asks about %v", isAll, l.held)
		}
	})
}

// Somebody asks whether any program has a file. One that does not answer is no yes, and never hides that of another one.
func TestFindsBesideASilentProgram(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l looks
		answers := make(chan struct{})
		finds := func(who int) (is, isUnsure bool) {
			return l.finds([]int{1, 2, 3}, 3*time.Second, func(pid int) bool {
				if pid == 1 {
					<-answers
				}
				return pid == who
			})
		}
		for range 2 {
			if is, isUnsure := finds(3); !is || isUnsure {
				t.Errorf("the third one has it: %v, unsure %v", is, isUnsure)
			}
			if is, isUnsure := finds(0); is || !isUnsure {
				t.Errorf("none of the others has it: %v, unsure %v", is, isUnsure)
			}
		}
		close(answers)
		synctest.Wait()
		if is, isUnsure := finds(0); is || isUnsure {
			t.Errorf("all have answered: %v, unsure %v", is, isUnsure)
		}
		if is, isUnsure := finds(1); !is || isUnsure {
			t.Errorf("the first one has it: %v, unsure %v", is, isUnsure)
		}
	})
}

func TestLooksAtNobody(t *testing.T) {
	var l looks
	if l.each(nil, time.Second, func(int) {}) {
		t.Error("the system names no program, and that counts as an answer")
	}
	var mu sync.Mutex
	var got []int
	if !l.each([]int{3, 1, 2}, time.Minute, func(pid int) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, pid)
	}) {
		t.Error("it has not everybody")
	}
	if slices.Sort(got); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("it has asked about %v", got)
	}
}

// A question about one program waits only for a moment. As long as it has no answer, everybody else hears at once that nobody can say it.
func TestLooksAtOneProgram(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var l looks
		answers := make(chan struct{})
		var asked atomic.Int32
		for i := range 3 {
			began := time.Now()
			is, ok := answerAbout(&l, 7, func() string {
				asked.Add(1)
				<-answers
				return "late"
			})
			if took := time.Since(began); is != "" || ok || i == 0 && took != answersIn || i > 0 && took > 0 {
				t.Errorf("question %d: %q, %v, after %v", i, is, ok, took)
			}
		}
		if is, ok := answerAbout(&l, 8, func() string { return "another" }); is != "another" || !ok {
			t.Errorf("about another one: %q, %v", is, ok)
		}
		close(answers)
		synctest.Wait()
		if is, ok := answerAbout(&l, 7, func() string { return "now" }); is != "now" || !ok || asked.Load() != 1 {
			t.Errorf("after the answer: %q, %v, and %d questions had none", is, ok, asked.Load())
		}
	})
}
