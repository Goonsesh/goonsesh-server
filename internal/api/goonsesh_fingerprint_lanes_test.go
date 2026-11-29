package api

import (
	"sync"
	"testing"
	"time"
)

// Two lanes share one list: every video is hashed once, the two at the same time, and the second
// lane only ever on the processor.
func TestFingerprintLanesShareTheList(t *testing.T) {
	jobs := []int{1, 2, 3, 4, 5, 6, 7, 8}
	var mu sync.Mutex
	done := map[int]int{}
	running, most, onProcessor := 0, 0, 0
	goonseshInLanes(jobs, func() bool { return true }, func(job int, softwareOnly bool) bool {
		mu.Lock()
		running++
		most = max(most, running)
		if softwareOnly {
			onProcessor++
		}
		mu.Unlock()
		time.Sleep(15 * time.Millisecond)
		mu.Lock()
		running--
		done[job]++
		mu.Unlock()
		return true
	})
	if len(done) != len(jobs) {
		t.Fatalf("hashed %v, want every one of %v", done, jobs)
	}
	for job, times := range done {
		if times != 1 {
			t.Errorf("video %d hashed %d times", job, times)
		}
	}
	if most != 2 || onProcessor == 0 || onProcessor == len(jobs) {
		t.Errorf("at most %d at a time, %d of %d on the processor", most, onProcessor, len(jobs))
	}
}

// Without a graphics card there is one lane, and it may use anything; a card that gives up in the
// middle ends the second lane before its next video.
func TestFingerprintLanesNeedACardForTheSecond(t *testing.T) {
	var mu sync.Mutex
	var lanes []bool
	goonseshInLanes([]int{1, 2, 3}, func() bool { return false }, func(_ int, softwareOnly bool) bool {
		mu.Lock()
		lanes = append(lanes, softwareOnly)
		mu.Unlock()
		return true
	})
	if len(lanes) != 3 || lanes[0] || lanes[1] || lanes[2] {
		t.Errorf("no card: lanes %v, want three videos on the one lane", lanes)
	}

	asked, onProcessor := 0, 0
	goonseshInLanes([]int{1, 2, 3, 4, 5, 6}, func() bool {
		mu.Lock()
		defer mu.Unlock()
		asked++
		return asked == 1
	}, func(_ int, softwareOnly bool) bool {
		mu.Lock()
		if softwareOnly {
			onProcessor++
		}
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		return true
	})
	if onProcessor != 1 {
		t.Errorf("the card gave up after one video: %d on the processor, want 1", onProcessor)
	}
}

// A video that ends the round (goonsesh away, fingerprints switched off) is the last one taken:
// the other lane finishes the one it has, and nothing after it starts.
func TestFingerprintLanesStopTakingVideos(t *testing.T) {
	var mu sync.Mutex
	started := 0
	goonseshInLanes([]int{1, 2, 3, 4, 5, 6, 7, 8}, func() bool { return true }, func(job int, _ bool) bool {
		mu.Lock()
		started++
		mu.Unlock()
		time.Sleep(10 * time.Millisecond)
		return false
	})
	if started > 2 {
		t.Errorf("%d videos started after the round was over, want at most the two in hand", started)
	}

	// One video: no second lane at all.
	lanes := 0
	goonseshInLanes([]int{1}, func() bool { lanes++; return true }, func(int, bool) bool { return true })
	if lanes != 0 {
		t.Errorf("a second lane was asked for with one video to do")
	}
}

// What is kept of a video that was sent says whether goonsesh has its keyframes.
func TestFingerprintRecordSaysKeyframes(t *testing.T) {
	ticks := goonseshFingerprintJob{key: "abc"}
	keyframes := goonseshFingerprintJob{key: "abc", keyframes: true}
	if ticks.record() != "abc" || keyframes.record() != "abc"+goonseshKeyframesMark || ticks.record() == keyframes.record() {
		t.Errorf("records %q and %q", ticks.record(), keyframes.record())
	}
}
