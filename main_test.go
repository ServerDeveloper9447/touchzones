//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDecideZone(t *testing.T) {
	maxX := 3200.0
	maxY := 1800.0

	tests := []struct {
		name         string
		x0           int32
		y0           int32
		expectedZone Zone
		expectedLast float64
	}{
		{
			name:         "right edge",
			x0:           3100, // > 3200 * 0.94 = 3008
			y0:           500,
			expectedZone: ZoneRight,
			expectedLast: 500,
		},
		{
			name:         "left edge",
			x0:           100, // < 3200 * 0.06 = 192
			y0:           500,
			expectedZone: ZoneLeft,
			expectedLast: 500,
		},
		{
			name:         "top edge",
			x0:           1500,
			y0:           100, // < 1800 * 0.08 = 144
			expectedZone: ZoneTop,
			expectedLast: 1500,
		},
		{
			name:         "center zone none",
			x0:           1500,
			y0:           900,
			expectedZone: ZoneNone,
			expectedLast: 900,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			touch := &Touch{
				zone:  ZoneUndecided,
				x0:    tt.x0,
				hasX0: true,
				y0:    tt.y0,
				hasY0: true,
			}
			decideZone(touch, maxX, maxY)
			if touch.zone != tt.expectedZone {
				t.Fatalf("expected zone %v, got %v", tt.expectedZone, touch.zone)
			}
			if !touch.hasLast || touch.last != tt.expectedLast {
				t.Fatalf("expected last %v, got %v", tt.expectedLast, touch.last)
			}
		})
	}
}

func TestDecideZoneIncomplete(t *testing.T) {
	maxX := 3200.0
	maxY := 1800.0

	touch := &Touch{
		zone:  ZoneUndecided,
		x0:    100,
		hasX0: true,
		hasY0: false,
	}
	decideZone(touch, maxX, maxY)
	if touch.zone != ZoneUndecided {
		t.Fatalf("expected undecided zone when y0 is missing")
	}

	touch2 := &Touch{
		zone:  ZoneUndecided,
		y0:    100,
		hasX0: false,
		hasY0: true,
	}
	decideZone(touch2, maxX, maxY)
	if touch2.zone != ZoneUndecided {
		t.Fatalf("expected undecided zone when x0 is missing")
	}
}

func TestAccumulator(t *testing.T) {
	step := 50.0

	// Test positive accumulator (upward movement)
	acc := 125.0
	steps := 0
	for math.Abs(acc) >= step {
		if acc > 0 {
			steps++
			acc -= step
		} else {
			steps--
			acc += step
		}
	}
	if steps != 2 {
		t.Fatalf("expected 2 steps, got %d", steps)
	}
	if acc != 25.0 {
		t.Fatalf("expected remaining acc 25.0, got %f", acc)
	}

	// Test negative accumulator (downward movement)
	acc = -125.0
	steps = 0
	for math.Abs(acc) >= step {
		if acc > 0 {
			steps++
			acc -= step
		} else {
			steps--
			acc += step
		}
	}
	if steps != -2 {
		t.Fatalf("expected -2 steps, got %d", steps)
	}
	if acc != -25.0 {
		t.Fatalf("expected remaining acc -25.0, got %f", acc)
	}
}

func TestTapConditions(t *testing.T) {
	// Good 4-finger tap
	start := 10.0
	now := 10.15
	tapMoved := false
	tapPeak := 4

	if !((now-start) < maxTapTime && !tapMoved && (tapPeak == 4 || tapPeak == 5)) {
		t.Fatalf("tap should have passed")
	}

	// Moved tap
	tapMoved = true
	if (now-start) < maxTapTime && !tapMoved && (tapPeak == 4 || tapPeak == 5) {
		t.Fatalf("moved tap should be suppressed")
	}

	// Slow tap (> 0.25s)
	tapMoved = false
	now = 10.30
	if (now-start) < maxTapTime && !tapMoved && (tapPeak == 4 || tapPeak == 5) {
		t.Fatalf("slow tap should be suppressed")
	}

	// 3-finger tap
	now = 10.10
	tapPeak = 3
	if (now-start) < maxTapTime && !tapMoved && (tapPeak == 4 || tapPeak == 5) {
		t.Fatalf("3-finger tap should be suppressed")
	}
}

func TestEdgeTapConditions(t *testing.T) {
	evalEdgeTap := func(now, tapStart, curMaxTapTime float64, tapMoved, sliderFired bool, tapPeak, maxActiveTouches int, zone Zone) bool {
		return (now-tapStart) < curMaxTapTime && !tapMoved && !sliderFired && (tapPeak == 1 || tapPeak == 0) && maxActiveTouches <= 1 && (zone == ZoneLeft || zone == ZoneRight || zone == ZoneTop)
	}

	start := 10.0
	curMaxTapTime := 0.25

	// Valid 1-finger left edge tap
	if !evalEdgeTap(10.15, start, curMaxTapTime, false, false, 1, 1, ZoneLeft) {
		t.Fatalf("expected left edge tap to pass")
	}

	// Valid 1-finger right edge tap
	if !evalEdgeTap(10.15, start, curMaxTapTime, false, false, 1, 1, ZoneRight) {
		t.Fatalf("expected right edge tap to pass")
	}

	// Valid 1-finger top edge tap
	if !evalEdgeTap(10.15, start, curMaxTapTime, false, false, 1, 1, ZoneTop) {
		t.Fatalf("expected top edge tap to pass")
	}

	// Zone None (center of touchpad) -> suppressed
	if evalEdgeTap(10.15, start, curMaxTapTime, false, false, 1, 1, ZoneNone) {
		t.Fatalf("center zone should be suppressed")
	}

	// Zone Undecided -> suppressed
	if evalEdgeTap(10.15, start, curMaxTapTime, false, false, 1, 1, ZoneUndecided) {
		t.Fatalf("undecided zone should be suppressed")
	}

	// Tap moved -> suppressed
	if evalEdgeTap(10.15, start, curMaxTapTime, true, false, 1, 1, ZoneLeft) {
		t.Fatalf("moved tap should be suppressed")
	}

	// Slider fired -> suppressed
	if evalEdgeTap(10.15, start, curMaxTapTime, false, true, 1, 1, ZoneLeft) {
		t.Fatalf("slider fired tap should be suppressed")
	}

	// Duration exceeded -> suppressed
	if evalEdgeTap(10.30, start, curMaxTapTime, false, false, 1, 1, ZoneLeft) {
		t.Fatalf("slow tap should be suppressed")
	}

	// Multi-finger by peak -> suppressed
	if evalEdgeTap(10.15, start, curMaxTapTime, false, false, 2, 1, ZoneLeft) {
		t.Fatalf("multi-finger peak should be suppressed")
	}

	// Multi-finger by active touches -> suppressed
	if evalEdgeTap(10.15, start, curMaxTapTime, false, false, 1, 2, ZoneLeft) {
		t.Fatalf("multi active touches should be suppressed")
	}
}

func TestParseCmd(t *testing.T) {
	tests := []struct {
		input    string
		expected []string
	}{
		{
			input:    `notify-send "4 fingers"`,
			expected: []string{"notify-send", "4 fingers"},
		},
		{
			input:    `notify-send '4-finger tap'`,
			expected: []string{"notify-send", "4-finger tap"},
		},
		{
			input:    `wpctl set-volume -l 1.0 @DEFAULT_AUDIO_SINK@ 2%+`,
			expected: []string{"wpctl", "set-volume", "-l", "1.0", "@DEFAULT_AUDIO_SINK@", "2%+"},
		},
		{
			input:    `echo "hello \"world\""`,
			expected: []string{"echo", `hello "world"`},
		},
		{
			input:    "",
			expected: nil,
		},
		{
			input:    "   ",
			expected: nil,
		},
	}

	for _, tt := range tests {
		got := parseCmd(tt.input)
		if len(got) != len(tt.expected) {
			t.Fatalf("for %q, expected %v (len %d), got %v (len %d)", tt.input, tt.expected, len(tt.expected), got, len(got))
		}
		for i := range got {
			if got[i] != tt.expected[i] {
				t.Fatalf("for %q at index %d: expected %q, got %q", tt.input, i, tt.expected[i], got[i])
			}
		}
	}
}

func TestGetLockPath(t *testing.T) {
	tempDir := t.TempDir()

	// With XDG_RUNTIME_DIR set
	t.Setenv("XDG_RUNTIME_DIR", tempDir)
	lockPath := getLockPath("/custom/config")
	expected := tempDir + "/touchzones.lock"
	if lockPath != expected {
		t.Fatalf("expected %q, got %q", expected, lockPath)
	}

	// Without XDG_RUNTIME_DIR
	t.Setenv("XDG_RUNTIME_DIR", "")
	customConfig := tempDir + "/cfg"
	lockPathFallback := getLockPath(customConfig)
	expectedFallback := customConfig + "/touchzones.lock"
	if lockPathFallback != expectedFallback {
		t.Fatalf("expected %q, got %q", expectedFallback, lockPathFallback)
	}
}

func TestGetRunningPIDNotRunning(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", tempDir)

	_, err := getRunningPID(tempDir)
	if err == nil {
		t.Fatalf("expected error when no lock file exists, got nil")
	}
}

func TestKillRunningDaemonNotRunning(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", tempDir)

	err := killDaemon(tempDir)
	if err == nil {
		t.Fatalf("expected error when no lock file exists, got nil")
	}
}

func TestLoadConfigEdgeTaps(t *testing.T) {
	tempDir := t.TempDir()
	cfgPath := filepath.Join(tempDir, "touchzones.conf")
	content := `
max_double_tap_time = 0.20
left_tap = notify-send "left tap"
left_double_tap = notify-send "left double tap"
right_tap = wpctl set-mute @DEFAULT_AUDIO_SINK@ toggle
right_double_tap = notify-send "right double tap"
top_tap = notify-send "top tap"
top_double_tap = notify-send "top double tap"
`
	if err := os.WriteFile(cfgPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test config: %v", err)
	}

	if err := loadConfig(cfgPath); err != nil {
		t.Fatalf("loadConfig failed: %v", err)
	}

	configMu.RLock()
	defer configMu.RUnlock()

	if maxDoubleTapTime != 0.20 {
		t.Errorf("expected maxDoubleTapTime 0.20, got %f", maxDoubleTapTime)
	}
	if !reflect.DeepEqual(cmdLeftTap, []string{"notify-send", "left tap"}) {
		t.Errorf("unexpected cmdLeftTap: %v", cmdLeftTap)
	}
	if !reflect.DeepEqual(cmdLeftDoubleTap, []string{"notify-send", "left double tap"}) {
		t.Errorf("unexpected cmdLeftDoubleTap: %v", cmdLeftDoubleTap)
	}
	if !reflect.DeepEqual(cmdRightTap, []string{"wpctl", "set-mute", "@DEFAULT_AUDIO_SINK@", "toggle"}) {
		t.Errorf("unexpected cmdRightTap: %v", cmdRightTap)
	}
	if !reflect.DeepEqual(cmdRightDoubleTap, []string{"notify-send", "right double tap"}) {
		t.Errorf("unexpected cmdRightDoubleTap: %v", cmdRightDoubleTap)
	}
	if !reflect.DeepEqual(cmdTopTap, []string{"notify-send", "top tap"}) {
		t.Errorf("unexpected cmdTopTap: %v", cmdTopTap)
	}
	if !reflect.DeepEqual(cmdTopDoubleTap, []string{"notify-send", "top double tap"}) {
		t.Errorf("unexpected cmdTopDoubleTap: %v", cmdTopDoubleTap)
	}
}

func TestEdgeTapDetectorImmediate(t *testing.T) {
	configMu.Lock()
	cmdLeftTap = []string{"left_single"}
	cmdLeftDoubleTap = nil
	configMu.Unlock()

	ch := make(chan []string, 10)
	detector := newEdgeTapDetector(func(args []string) {
		ch <- args
	})
	defer detector.Reset()

	detector.HandleTap(ZoneLeft, 10.0)

	select {
	case cmd := <-ch:
		if !reflect.DeepEqual(cmd, []string{"left_single"}) {
			t.Fatalf("expected left_single, got %v", cmd)
		}
	case <-time.After(50 * time.Millisecond):
		t.Fatal("timed out waiting for immediate single tap")
	}
}

func TestEdgeTapDetectorDoubleTap(t *testing.T) {
	configMu.Lock()
	cmdLeftTap = []string{"left_single"}
	cmdLeftDoubleTap = []string{"left_double"}
	maxDoubleTapTime = 0.15
	configMu.Unlock()

	ch := make(chan []string, 10)
	detector := newEdgeTapDetector(func(args []string) {
		ch <- args
	})
	defer detector.Reset()

	// First tap at t=10.0
	detector.HandleTap(ZoneLeft, 10.0)

	// Second tap at t=10.05 (within 0.15s window)
	detector.HandleTap(ZoneLeft, 10.05)

	select {
	case cmd := <-ch:
		if !reflect.DeepEqual(cmd, []string{"left_double"}) {
			t.Fatalf("expected left_double, got %v", cmd)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("timed out waiting for double tap")
	}

	// Ensure single tap never arrives
	select {
	case cmd := <-ch:
		t.Fatalf("unexpected command arrived: %v", cmd)
	case <-time.After(200 * time.Millisecond):
		// Success: single tap was cancelled
	}
}

func TestEdgeTapDetectorSingleTapDelayed(t *testing.T) {
	configMu.Lock()
	cmdRightTap = []string{"right_single"}
	cmdRightDoubleTap = []string{"right_double"}
	maxDoubleTapTime = 0.05
	configMu.Unlock()

	ch := make(chan []string, 10)
	detector := newEdgeTapDetector(func(args []string) {
		ch <- args
	})
	defer detector.Reset()

	detector.HandleTap(ZoneRight, 10.0)

	// It should NOT arrive immediately
	select {
	case cmd := <-ch:
		t.Fatalf("command fired too early: %v", cmd)
	case <-time.After(20 * time.Millisecond):
	}

	// It should arrive after the timeout
	select {
	case cmd := <-ch:
		if !reflect.DeepEqual(cmd, []string{"right_single"}) {
			t.Fatalf("expected right_single, got %v", cmd)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("timed out waiting for delayed single tap")
	}
}

func TestEdgeTapDetectorZoneSwitch(t *testing.T) {
	configMu.Lock()
	cmdLeftTap = []string{"left_single"}
	cmdLeftDoubleTap = []string{"left_double"}
	cmdRightTap = []string{"right_single"}
	cmdRightDoubleTap = nil
	maxDoubleTapTime = 0.20
	configMu.Unlock()

	ch := make(chan []string, 10)
	detector := newEdgeTapDetector(func(args []string) {
		ch <- args
	})
	defer detector.Reset()

	// Tap left
	detector.HandleTap(ZoneLeft, 10.0)

	// Tap right immediately
	detector.HandleTap(ZoneRight, 10.02)

	// Both left_single (flushed) and right_single (immediate because no right_double_tap) should arrive
	received := make([][]string, 0, 2)
	for i := 0; i < 2; i++ {
		select {
		case cmd := <-ch:
			received = append(received, cmd)
		case <-time.After(100 * time.Millisecond):
			t.Fatalf("timed out waiting for commands, got %v", received)
		}
	}

	if !reflect.DeepEqual(received[0], []string{"left_single"}) {
		t.Errorf("expected first cmd left_single, got %v", received[0])
	}
	if !reflect.DeepEqual(received[1], []string{"right_single"}) {
		t.Errorf("expected second cmd right_single, got %v", received[1])
	}
}

func TestEdgeTapDetectorFlushPending(t *testing.T) {
	configMu.Lock()
	cmdTopTap = []string{"top_single"}
	cmdTopDoubleTap = []string{"top_double"}
	maxDoubleTapTime = 0.20
	configMu.Unlock()

	ch := make(chan []string, 10)
	detector := newEdgeTapDetector(func(args []string) {
		ch <- args
	})
	defer detector.Reset()

	detector.HandleTap(ZoneTop, 10.0)
	detector.FlushPending()

	select {
	case cmd := <-ch:
		if !reflect.DeepEqual(cmd, []string{"top_single"}) {
			t.Fatalf("expected top_single, got %v", cmd)
		}
	case <-time.After(50 * time.Millisecond):
		t.Fatal("timed out waiting for flushed single tap")
	}
}

func TestEdgeTapDetectorSameZoneExpired(t *testing.T) {
	configMu.Lock()
	cmdLeftTap = []string{"left_single"}
	cmdLeftDoubleTap = []string{"left_double"}
	maxDoubleTapTime = 0.15
	configMu.Unlock()

	ch := make(chan []string, 10)
	detector := newEdgeTapDetector(func(args []string) {
		ch <- args
	})
	defer detector.Reset()

	// Tap 1 at t=10.0
	detector.HandleTap(ZoneLeft, 10.0)

	// Tap 2 at t=10.25 (exceeds 0.15s window) -> should flush Tap 1 as single tap
	detector.HandleTap(ZoneLeft, 10.25)

	select {
	case cmd := <-ch:
		if !reflect.DeepEqual(cmd, []string{"left_single"}) {
			t.Fatalf("expected flushed left_single, got %v", cmd)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("timed out waiting for flushed single tap")
	}

	// Tap 3 at t=10.30 (50ms after Tap 2) -> should register double tap with Tap 2
	detector.HandleTap(ZoneLeft, 10.30)

	select {
	case cmd := <-ch:
		if !reflect.DeepEqual(cmd, []string{"left_double"}) {
			t.Fatalf("expected left_double, got %v", cmd)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("timed out waiting for double tap")
	}
}

func TestLoadConfigSwipeModesAndComments(t *testing.T) {
	tempDir := t.TempDir()
	cfgPath := filepath.Join(tempDir, "touchzones.conf")
	content := `
edge=0.10 # custom edge
left_mode=after_swipe#no space comment
right_mode = while_swiping # spaces and comment
top_mode = after_swipe
top_tap = notify-send "hello # world" # trailing comment
`
	if err := os.WriteFile(cfgPath, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test config: %v", err)
	}

	if err := loadConfig(cfgPath); err != nil {
		t.Fatalf("loadConfig failed: %v", err)
	}

	configMu.RLock()
	defer configMu.RUnlock()

	if edge != 0.10 {
		t.Errorf("expected edge 0.10, got %f", edge)
	}
	if leftMode != ModeAfterSwipe {
		t.Errorf("expected leftMode ModeAfterSwipe, got %v", leftMode)
	}
	if rightMode != ModeWhileSwiping {
		t.Errorf("expected rightMode ModeWhileSwiping, got %v", rightMode)
	}
	if topMode != ModeAfterSwipe {
		t.Errorf("expected topMode ModeAfterSwipe, got %v", topMode)
	}
	if !reflect.DeepEqual(cmdTopTap, []string{"notify-send", "hello # world"}) {
		t.Errorf("unexpected cmdTopTap: %v", cmdTopTap)
	}
}

func TestHandleAfterSwipe(t *testing.T) {
	configMu.Lock()
	leftMode = ModeAfterSwipe
	rightMode = ModeWhileSwiping
	topMode = ModeAfterSwipe
	cmdLeftEdgeUp = []string{"left_up"}
	cmdLeftEdgeDown = []string{"left_down"}
	cmdRightEdgeUp = []string{"right_up"}
	cmdRightEdgeDown = []string{"right_down"}
	cmdTopEdgeLeft = []string{"playerctl", "previous"}
	cmdTopEdgeRight = []string{"playerctl", "next"}
	configMu.Unlock()

	var fired [][]string
	spawner := func(args []string) {
		fired = append(fired, args)
	}

	// Top edge swipe right (positive acc >= stepH)
	handleAfterSwipe(&Touch{zone: ZoneTop, acc: 150, swiped: true}, 50, 100, spawner)
	// Top edge swipe left (negative acc <= -stepH)
	handleAfterSwipe(&Touch{zone: ZoneTop, acc: -150, swiped: true}, 50, 100, spawner)
	// Left edge swipe up (positive acc >= step)
	handleAfterSwipe(&Touch{zone: ZoneLeft, acc: 80, swiped: true}, 50, 100, spawner)
	// Left edge swipe down (negative acc <= -step)
	handleAfterSwipe(&Touch{zone: ZoneLeft, acc: -80, swiped: true}, 50, 100, spawner)
	// Right edge is ModeWhileSwiping -> should not fire on release
	handleAfterSwipe(&Touch{zone: ZoneRight, acc: 80, swiped: true}, 50, 100, spawner)
	// Cancelled swipe (acc < step) -> should not fire
	handleAfterSwipe(&Touch{zone: ZoneTop, acc: 30, swiped: true}, 50, 100, spawner)
	// Not swiped -> should not fire
	handleAfterSwipe(&Touch{zone: ZoneTop, acc: 150, swiped: false}, 50, 100, spawner)
	// Multi-touch cancelled (ZoneNone) -> should not fire
	handleAfterSwipe(&Touch{zone: ZoneNone, acc: 150, swiped: true}, 50, 100, spawner)

	expected := [][]string{
		{"playerctl", "next"},
		{"playerctl", "previous"},
		{"left_up"},
		{"left_down"},
	}
	if !reflect.DeepEqual(fired, expected) {
		t.Fatalf("expected %v, got %v", expected, fired)
	}
}

func TestInitConfig(t *testing.T) {
	tempDir := t.TempDir()
	cfgPath := filepath.Join(tempDir, "sub", "touchzones.conf")

	// 1. Create new config when none exists
	added, created, err := initConfig(cfgPath)
	if err != nil {
		t.Fatalf("initConfig create failed: %v", err)
	}
	if !created || added != 0 {
		t.Fatalf("expected created=true, added=0, got created=%v, added=%d", created, added)
	}
	gotBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("reading created config: %v", err)
	}
	if string(gotBytes) != defaultConfig {
		t.Fatalf("created config does not match defaultConfig")
	}

	// 2. Existing partial config with out-of-order options, no spaces, inline comments, and empty values
	partial := "# User custom config\n" +
		"top_double_tap = notify-send \"top\"\n" +
		"edge=0.12\n" +
		"step = 0.05 # custom step\n" +
		"tap_4 =\n" +
		"# left_mode = after_swipe\n" // commented out -> should still be added!
	if err := os.WriteFile(cfgPath, []byte(partial), 0644); err != nil {
		t.Fatalf("writing partial config: %v", err)
	}

	added, created, err = initConfig(cfgPath)
	if err != nil {
		t.Fatalf("initConfig update failed: %v", err)
	}
	if created || added == 0 {
		t.Fatalf("expected created=false and added>0, got created=%v, added=%d", created, added)
	}

	updatedBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("reading updated config: %v", err)
	}
	updated := string(updatedBytes)

	// Verify user lines are retained verbatim
	if !strings.HasPrefix(updated, partial) {
		t.Fatalf("existing user config was not retained verbatim:\ngot:\n%s", updated)
	}

	// Verify existing keys were NOT duplicated
	if strings.Count(updated, "edge=") != 1 || strings.Contains(updated, "edge = 0.06") {
		t.Errorf("existing 'edge' option should not be overwritten or duplicated:\n%s", updated)
	}
	if strings.Contains(updated, "step = 0.03") {
		t.Errorf("existing 'step' option should not be duplicated:\n%s", updated)
	}
	if strings.Count(updated, "tap_4") != 1 {
		t.Errorf("existing 'tap_4' option should not be duplicated:\n%s", updated)
	}
	if strings.Count(updated, "top_double_tap") != 1 {
		t.Errorf("existing out-of-order 'top_double_tap' option should not be duplicated:\n%s", updated)
	}

	// Verify missing keys were added (including left_mode which was only commented out)
	if !strings.Contains(updated, "\nleft_mode = while_swiping\n") {
		t.Errorf("expected 'left_mode = while_swiping' to be added:\n%s", updated)
	}

	// 3. Running initConfig again should be a no-op
	added2, created2, err := initConfig(cfgPath)
	if err != nil {
		t.Fatalf("second initConfig failed: %v", err)
	}
	if created2 || added2 != 0 {
		t.Fatalf("expected created=false, added=0 on second run, got created=%v, added=%d", created2, added2)
	}
	afterSecondBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("reading config after second run: %v", err)
	}
	if string(afterSecondBytes) != updated {
		t.Fatalf("second initConfig modified the file unexpectedly")
	}
}

func TestFindSettingsToolOrder(t *testing.T) {
	makeLookPath := func(available map[string]string) func(string) (string, error) {
		return func(name string) (string, error) {
			if p, ok := available[name]; ok {
				return p, nil
			}
			return "", os.ErrNotExist
		}
	}

	// 1. zenity takes precedence over everything when a display is available
	name, bin, ok := findSettingsTool(makeLookPath(map[string]string{
		"nvim":   "/usr/bin/nvim",
		"vim":    "/usr/bin/vim",
		"zenity": "/usr/bin/zenity",
	}), true)
	if !ok || name != "zenity" || bin != "/usr/bin/zenity" {
		t.Fatalf("expected zenity, got ok=%v name=%q bin=%q", ok, name, bin)
	}

	// 2. Without a display, zenity is skipped even if installed
	name, _, ok = findSettingsTool(makeLookPath(map[string]string{
		"vim":    "/usr/bin/vim",
		"zenity": "/usr/bin/zenity",
	}), false)
	if !ok || name != "vim" {
		t.Fatalf("expected vim when headless, got ok=%v name=%q", ok, name)
	}

	// 3. Without zenity: vim -> vi -> nano -> ed -> nvim
	name, _, ok = findSettingsTool(makeLookPath(map[string]string{
		"nvim": "/usr/bin/nvim",
		"nano": "/usr/bin/nano",
		"vi":   "/usr/bin/vi",
	}), true)
	if !ok || name != "vi" {
		t.Fatalf("expected vi before nano/nvim, got ok=%v name=%q", ok, name)
	}

	// 4. Only nvim available
	name, _, ok = findSettingsTool(makeLookPath(map[string]string{
		"nvim": "/usr/bin/nvim",
	}), true)
	if !ok || name != "nvim" {
		t.Fatalf("expected nvim, got ok=%v name=%q", ok, name)
	}

	// 5. None available
	name, bin, ok = findSettingsTool(makeLookPath(map[string]string{}), true)
	if ok || name != "" || bin != "" {
		t.Fatalf("expected none found, got ok=%v name=%q bin=%q", ok, name, bin)
	}
}

func TestReadAndUpdateConfigEntries(t *testing.T) {
	tempDir := t.TempDir()
	cfgPath := filepath.Join(tempDir, "touchzones.conf")
	initial := "# Header\nedge=0.06 # comment\nleft_mode = while_swiping\ntap_4 =\n"
	if err := os.WriteFile(cfgPath, []byte(initial), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	entries, err := readConfigEntries(cfgPath)
	if err != nil {
		t.Fatalf("readConfigEntries failed: %v", err)
	}
	expected := []configEntry{
		{key: "edge", value: "0.06"},
		{key: "left_mode", value: "while_swiping"},
		{key: "tap_4", value: ""},
	}
	if !reflect.DeepEqual(entries, expected) {
		t.Fatalf("expected %v, got %v", expected, entries)
	}

	if err := updateConfigEntry(cfgPath, "left_mode", "after_swipe"); err != nil {
		t.Fatalf("updateConfigEntry failed: %v", err)
	}
	if err := updateConfigEntry(cfgPath, "edge", ""); err != nil {
		t.Fatalf("updateConfigEntry clear failed: %v", err)
	}

	updatedBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	updated := string(updatedBytes)
	if !strings.HasPrefix(updated, "# Header\n") {
		t.Errorf("header comment lost:\n%s", updated)
	}
	if !strings.Contains(updated, "left_mode = after_swipe\n") {
		t.Errorf("left_mode not updated:\n%s", updated)
	}
	if !strings.Contains(updated, "edge =\n") {
		t.Errorf("edge not cleared:\n%s", updated)
	}
}

func TestIsNewerVersion(t *testing.T) {
	tests := []struct {
		latest  string
		current string
		want    bool
	}{
		{"v1.3.0", "1.2.0", true},
		{"v1.2.1", "1.2.0", true},
		{"v2.0.0", "1.9.9", true},
		{"v1.2.0", "1.2.0", false},
		{"1.2.0", "1.2.0", false},
		{"v1.1.0", "1.2.0", false},
		{"invalid", "1.2.0", false},
		{"v1.3.0", "invalid", false},
	}
	for _, tt := range tests {
		if got := isNewerVersion(tt.latest, tt.current); got != tt.want {
			t.Errorf("isNewerVersion(%q, %q) = %v, want %v", tt.latest, tt.current, got, tt.want)
		}
	}
}

func TestParseChecksumsTxt(t *testing.T) {
	body := "a4b0571b3c79fe8dd4b4847d31083bb9a69367055f142dda50ebf2482aa73b27  touchzones-linux-amd64\n" +
		"bdca6354995afe88441670fee8da11a57bc4999a1541565cb789459378c054d9  touchzones-linux-arm64\n"

	sum, ok := parseChecksumsTxt(body, "touchzones-linux-arm64")
	if !ok || sum != "bdca6354995afe88441670fee8da11a57bc4999a1541565cb789459378c054d9" {
		t.Fatalf("unexpected checksum parse result: ok=%v sum=%q", ok, sum)
	}
	if _, ok := parseChecksumsTxt(body, "touchzones-linux-386"); ok {
		t.Fatalf("expected missing asset to return ok=false")
	}
}

func TestResolveSHA256AndDownloadAndVerify(t *testing.T) {
	payload := []byte("fake-touchzones-binary-content")
	sumBytes := sha256.Sum256(payload)
	validSum := hex.EncodeToString(sumBytes[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bin":
			_, _ = w.Write(payload)
		case "/checksums.txt":
			_, _ = w.Write([]byte(validSum + "  touchzones-linux-amd64\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := &http.Client{Timeout: 5 * time.Second}

	// 1. Direct digest on asset
	rel1 := githubRelease{
		TagName: "v1.3.0",
		Assets: []githubAsset{
			{Name: "touchzones-linux-amd64", Digest: "sha256:" + validSum, BrowserDownloadURL: srv.URL + "/bin"},
		},
	}
	gotSum, err := resolveExpectedSHA256(client, rel1, rel1.Assets[0])
	if err != nil || gotSum != validSum {
		t.Fatalf("resolveExpectedSHA256 digest failed: sum=%q err=%v", gotSum, err)
	}

	// 2. Fallback to checksums.txt when digest is empty
	rel2 := githubRelease{
		TagName: "v1.3.0",
		Assets: []githubAsset{
			{Name: "touchzones-linux-amd64", BrowserDownloadURL: srv.URL + "/bin"},
			{Name: "checksums.txt", BrowserDownloadURL: srv.URL + "/checksums.txt"},
		},
	}
	gotSum2, err := resolveExpectedSHA256(client, rel2, rel2.Assets[0])
	if err != nil || gotSum2 != validSum {
		t.Fatalf("resolveExpectedSHA256 checksums.txt failed: sum=%q err=%v", gotSum2, err)
	}

	// 3. Valid download & verify
	tmpPath, err := downloadAndVerify(client, srv.URL+"/bin", validSum)
	if err != nil {
		t.Fatalf("downloadAndVerify failed: %v", err)
	}
	defer os.Remove(tmpPath)

	info, err := os.Stat(tmpPath)
	if err != nil {
		t.Fatalf("stat failed: %v", err)
	}
	if info.Mode()&0111 == 0 {
		t.Errorf("expected executable permission on %s, got %v", tmpPath, info.Mode())
	}

	// 4. Checksum mismatch must fail
	if _, err := downloadAndVerify(client, srv.URL+"/bin", strings.Repeat("0", 64)); err == nil {
		t.Fatalf("expected checksum mismatch error, got nil")
	}
}


