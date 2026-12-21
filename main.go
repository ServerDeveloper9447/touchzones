//go:build linux

package main

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/holoplot/go-evdev"
)

const version = "1.3.1"

var (
	configMu sync.RWMutex

	edge                   = 0.06
	topEdge                = 0.08
	maxTapTime             = 0.25 // seconds
	maxDoubleTapTime       = 0.30 // seconds
	maxTapMove       int32 = 120  // position delta
	stepFactor             = 0.03
)

type Zone int

const (
	ZoneUndecided Zone = iota
	ZoneNone
	ZoneLeft
	ZoneRight
	ZoneTop
)

type SwipeMode int

const (
	ModeWhileSwiping SwipeMode = iota
	ModeAfterSwipe
)

func parseSwipeMode(val string) (SwipeMode, bool) {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "while_swiping":
		return ModeWhileSwiping, true
	case "after_swipe":
		return ModeAfterSwipe, true
	default:
		return ModeWhileSwiping, false
	}
}

type Touch struct {
	zone    Zone
	last    float64
	hasLast bool
	acc     float64
	x0      int32
	hasX0   bool
	y0      int32
	hasY0   bool
	swiped  bool
}

var (
	leftMode  = ModeWhileSwiping
	rightMode = ModeWhileSwiping
	topMode   = ModeWhileSwiping

	cmdLeftEdgeUp    = []string{"brightnessctl", "-q", "set", "3%+"}
	cmdLeftEdgeDown  = []string{"brightnessctl", "-q", "-n1", "set", "3%-"}
	cmdRightEdgeUp   = []string{"wpctl", "set-volume", "-l", "1.0", "@DEFAULT_AUDIO_SINK@", "2%+"}
	cmdRightEdgeDown = []string{"wpctl", "set-volume", "@DEFAULT_AUDIO_SINK@", "2%-"}
	cmdTopEdgeLeft   []string
	cmdTopEdgeRight  []string

	cmdLeftTap        []string
	cmdLeftDoubleTap  []string
	cmdRightTap       []string
	cmdRightDoubleTap []string
	cmdTopTap         []string
	cmdTopDoubleTap   []string

	taps = map[int][]string{
		4: {},
		5: {},
	}

	fingerCodes = map[evdev.EvCode]int{
		evdev.BTN_TOOL_FINGER:    1,
		evdev.BTN_TOOL_DOUBLETAP: 2,
		evdev.BTN_TOOL_TRIPLETAP: 3,
		evdev.BTN_TOOL_QUADTAP:   4,
		evdev.BTN_TOOL_QUINTTAP:  5,
	}

	//go:embed touchzones.conf.default
	defaultConfig string

	homeDir = cmp.Or(os.Getenv("XDG_CONFIG_HOME"), os.Getenv("HOME"))
	configDir string
)

func getSingleTapCmd(zone Zone) []string {
	switch zone {
	case ZoneLeft:
		return cmdLeftTap
	case ZoneRight:
		return cmdRightTap
	case ZoneTop:
		return cmdTopTap
	default:
		return nil
	}
}

func getDoubleTapCmd(zone Zone) []string {
	switch zone {
	case ZoneLeft:
		return cmdLeftDoubleTap
	case ZoneRight:
		return cmdRightDoubleTap
	case ZoneTop:
		return cmdTopDoubleTap
	default:
		return nil
	}
}

type EdgeTapDetector struct {
	mu           sync.Mutex
	pendingZone  Zone
	pendingTimer *time.Timer
	lastTapTime  float64
	spawner      func([]string)
}

func newEdgeTapDetector(spawner func([]string)) *EdgeTapDetector {
	if spawner == nil {
		spawner = spawn
	}
	return &EdgeTapDetector{
		spawner: spawner,
	}
}

func (d *EdgeTapDetector) cancelPendingLocked() {
	if d.pendingTimer != nil {
		d.pendingTimer.Stop()
		d.pendingTimer = nil
	}
	d.pendingZone = ZoneNone
}

func (d *EdgeTapDetector) flushPendingLocked() {
	if d.pendingTimer != nil {
		d.pendingTimer.Stop()
		d.pendingTimer = nil
	}
	zone := d.pendingZone
	d.pendingZone = ZoneNone
	if zone != ZoneNone {
		configMu.RLock()
		cmd := getSingleTapCmd(zone)
		configMu.RUnlock()
		if len(cmd) > 0 {
			d.spawner(cmd)
		}
	}
}

func (d *EdgeTapDetector) FlushPending() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.flushPendingLocked()
}

func (d *EdgeTapDetector) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cancelPendingLocked()
	d.lastTapTime = 0
}

func (d *EdgeTapDetector) HandleTap(zone Zone, now float64) {
	d.mu.Lock()
	defer d.mu.Unlock()

	configMu.RLock()
	doubleCmd := getDoubleTapCmd(zone)
	singleCmd := getSingleTapCmd(zone)
	curMaxDoubleTime := maxDoubleTapTime
	configMu.RUnlock()

	// If no double tap command is configured, fire single tap immediately
	if len(doubleCmd) == 0 {
		if d.pendingZone != ZoneNone {
			d.flushPendingLocked()
		}
		if len(singleCmd) > 0 {
			d.spawner(singleCmd)
		}
		return
	}

	// If there is an active pending tap in the same zone within maxDoubleTapTime: Double Tap!
	if d.pendingZone == zone && (now-d.lastTapTime) <= curMaxDoubleTime {
		d.cancelPendingLocked()
		d.spawner(doubleCmd)
		return
	}

	// Flush any existing pending tap before starting a new one
	if d.pendingZone != ZoneNone {
		d.flushPendingLocked()
	}

	// Start pending timer for single tap while waiting for potential double tap
	d.pendingZone = zone
	d.lastTapTime = now
	d.pendingTimer = time.AfterFunc(time.Duration(curMaxDoubleTime*float64(time.Second)), func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.pendingZone == zone {
			d.pendingZone = ZoneNone
			d.pendingTimer = nil
			configMu.RLock()
			cmd := getSingleTapCmd(zone)
			configMu.RUnlock()
			if len(cmd) > 0 {
				d.spawner(cmd)
			}
		}
	})
}

func init() {
	if runtime.GOOS != "linux" {
		log.Fatalf("touchzones is only supported on Linux (running on %s)\n", runtime.GOOS)
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		log.Fatalf("touchzones is only supported on amd64 and arm64 architectures (running on %s)\n", runtime.GOARCH)
	}
}

func spawn(args []string) {
	if len(args) == 0 || args[0] == "" {
		return
	}
	cmd := exec.Command(args[0], args[1:]...)
	if err := cmd.Start(); err != nil {
		return
	}
	go func() {
		_ = cmd.Wait()
	}()
}

func absInt32(n int32) int32 {
	if n < 0 {
		return -n
	}
	return n
}

func decideZone(t *Touch, maxX, maxY float64) {
	if t.zone != ZoneUndecided || !t.hasX0 || !t.hasY0 {
		return
	}
	configMu.RLock()
	curEdge := edge
	curTopEdge := topEdge
	configMu.RUnlock()

	fx0 := float64(t.x0)
	fy0 := float64(t.y0)
	if fx0 > maxX*(1.0-curEdge) {
		t.zone = ZoneRight
		t.last = fy0
		t.hasLast = true
	} else if fx0 < maxX*curEdge {
		t.zone = ZoneLeft
		t.last = fy0
		t.hasLast = true
	} else if fy0 < maxY*curTopEdge {
		t.zone = ZoneTop
		t.last = fx0
		t.hasLast = true
	} else {
		t.zone = ZoneNone
		t.last = fy0
		t.hasLast = true
	}
}

func findTouchpad() (*evdev.InputDevice, float64, float64, error) {
	paths, err := evdev.ListDevicePaths()
	if err != nil {
		return nil, 0, 0, fmt.Errorf("listing input devices: %w", err)
	}
	for _, p := range paths {
		if strings.Contains(strings.ToLower(p.Name), "touchpad") {
			dev, err := evdev.Open(p.Path)
			if err != nil {
				continue
			}
			abs, err := dev.AbsInfos()
			if err != nil {
				dev.Close()
				continue
			}
			xInfo, okX := abs[evdev.ABS_MT_POSITION_X]
			yInfo, okY := abs[evdev.ABS_MT_POSITION_Y]
			if !okX || !okY {
				dev.Close()
				continue
			}
			return dev, float64(xInfo.Maximum), float64(yInfo.Maximum), nil
		}
	}
	return nil, 0, 0, fmt.Errorf("no touchpad device with multi-touch support found")
}

func fileExists(path string) (bool, error) {
	info, err := os.Stat(path)
	if err == nil {
		return !info.IsDir(), nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func parseCmd(val string) []string {
	var args []string
	var current strings.Builder
	inQuote := rune(0)
	escaped := false
	hasToken := false

	for _, r := range val {
		if escaped {
			current.WriteRune(r)
			escaped = false
			hasToken = true
			continue
		}

		if r == '\\' && inQuote != '\'' {
			escaped = true
			continue
		}

		if inQuote != 0 {
			if r == inQuote {
				inQuote = 0
			} else {
				current.WriteRune(r)
			}
			continue
		}

		switch r {
		case '"', '\'':
			inQuote = r
			hasToken = true
		case ' ', '\t', '\n', '\r':
			if hasToken {
				args = append(args, current.String())
				current.Reset()
				hasToken = false
			}
		default:
			current.WriteRune(r)
			hasToken = true
		}
	}

	if hasToken {
		args = append(args, current.String())
	}

	return args
}

func stripInlineComment(val string) string {
	inQuote := rune(0)
	escaped := false

	for i, r := range val {
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' && inQuote != '\'' {
			escaped = true
			continue
		}
		if inQuote != 0 {
			if r == inQuote {
				inQuote = 0
			}
			continue
		}
		if r == '"' || r == '\'' {
			inQuote = r
		} else if r == '#' {
			return strings.TrimSpace(val[:i])
		}
	}
	return strings.TrimSpace(val)
}

func parseConfigLine(line string) (key, val string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", false
	}
	parts := strings.SplitN(trimmed, "=", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	key = strings.TrimSpace(parts[0])
	if key == "" {
		return "", "", false
	}
	return key, stripInlineComment(parts[1]), true
}

func initConfig(configPath string) (added int, created bool, err error) {
	exists, err := fileExists(configPath)
	if err != nil {
		return 0, false, fmt.Errorf("checking config file: %w", err)
	}
	if !exists {
		if err := os.MkdirAll(path.Dir(configPath), 0755); err != nil {
			return 0, false, fmt.Errorf("creating directory: %w", err)
		}
		if err := os.WriteFile(configPath, []byte(defaultConfig), 0644); err != nil {
			return 0, false, fmt.Errorf("creating file: %w", err)
		}
		return 0, true, nil
	}

	existingBytes, err := os.ReadFile(configPath)
	if err != nil {
		return 0, false, fmt.Errorf("reading existing config: %w", err)
	}
	existingContent := string(existingBytes)

	existingKeys := make(map[string]bool)
	scn := bufio.NewScanner(strings.NewReader(existingContent))
	for scn.Scan() {
		if key, _, ok := parseConfigLine(scn.Text()); ok {
			existingKeys[key] = true
		}
	}
	if err := scn.Err(); err != nil {
		return 0, false, fmt.Errorf("scanning existing config: %w", err)
	}

	var missingLines []string
	defScn := bufio.NewScanner(strings.NewReader(defaultConfig))
	for defScn.Scan() {
		line := defScn.Text()
		if key, _, ok := parseConfigLine(line); ok && !existingKeys[key] {
			missingLines = append(missingLines, line)
		}
	}

	if len(missingLines) == 0 {
		return 0, false, nil
	}

	var out strings.Builder
	out.WriteString(existingContent)
	if len(existingContent) > 0 && !strings.HasSuffix(existingContent, "\n") {
		out.WriteByte('\n')
	}
	for _, line := range missingLines {
		out.WriteString(line)
		out.WriteByte('\n')
	}

	if err := os.WriteFile(configPath, []byte(out.String()), 0644); err != nil {
		return 0, false, fmt.Errorf("updating config file: %w", err)
	}
	return len(missingLines), false, nil
}

var settingsTools = []string{"zenity", "vim", "vi", "nano", "ed", "nvim"}

func findSettingsTool(lookPath func(string) (string, error), hasDisplay bool) (name, binPath string, ok bool) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	for _, tool := range settingsTools {
		if tool == "zenity" && !hasDisplay {
			continue
		}
		if p, err := lookPath(tool); err == nil {
			return tool, p, true
		}
	}
	return "", "", false
}

type configEntry struct {
	key   string
	value string
}

func readConfigEntries(configPath string) ([]configEntry, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, err
	}
	var entries []configEntry
	scn := bufio.NewScanner(strings.NewReader(string(data)))
	for scn.Scan() {
		if key, val, ok := parseConfigLine(scn.Text()); ok {
			entries = append(entries, configEntry{key: key, value: val})
		}
	}
	return entries, scn.Err()
}

func updateConfigEntry(configPath, key, newValue string) error {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	updated := false
	formatted := key + " ="
	if newValue != "" {
		formatted = fmt.Sprintf("%s = %s", key, newValue)
	}
	for i, line := range lines {
		if k, _, ok := parseConfigLine(line); ok && k == key {
			lines[i] = formatted
			updated = true
			break
		}
	}
	if !updated {
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines[len(lines)-1] = formatted
			lines = append(lines, "")
		} else {
			lines = append(lines, formatted)
		}
	}
	return os.WriteFile(configPath, []byte(strings.Join(lines, "\n")), 0644)
}

func runZenitySettings(binPath, configPath string) error {
	for {
		entries, err := readConfigEntries(configPath)
		if err != nil {
			return fmt.Errorf("reading config: %w", err)
		}

		args := []string{
			"--list",
			"--title=touchzones Settings",
			"--text=Select an option to edit. Click Cancel when done.",
			"--column=Option",
			"--column=Value",
			"--width=650",
			"--height=500",
			"--",
		}
		valByKey := make(map[string]string, len(entries))
		for _, e := range entries {
			args = append(args, e.key, e.value)
			valByKey[e.key] = e.value
		}

		out, err := exec.Command(binPath, args...).Output()
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
				return nil
			}
			return fmt.Errorf("running zenity: %w", err)
		}

		selectedKey := strings.TrimSpace(string(out))
		if selectedKey == "" {
			return nil
		}

		isModeKey := selectedKey == "left_mode" || selectedKey == "right_mode" || selectedKey == "top_mode"
		var entryCmd *exec.Cmd
		if isModeKey {
			comboValues := "while_swiping|after_swipe"
			if valByKey[selectedKey] == "after_swipe" {
				comboValues = "after_swipe|while_swiping"
			}
			entryCmd = exec.Command(
				binPath,
				"--forms",
				"--title=Edit "+selectedKey,
				"--text=Select mode for "+selectedKey+":",
				"--add-combo=Mode",
				"--combo-values="+comboValues,
			)
		} else {
			entryCmd = exec.Command(
				binPath,
				"--entry",
				"--title=Edit "+selectedKey,
				"--text=Enter value for "+selectedKey+":",
				"--entry-text="+valByKey[selectedKey],
			)
		}
		entryOut, err := entryCmd.Output()
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
				continue
			}
			return fmt.Errorf("running zenity entry: %w", err)
		}

		newVal := strings.TrimRight(string(entryOut), "\r\n")
		if isModeKey && newVal == "" {
			continue
		}
		if err := updateConfigEntry(configPath, selectedKey, newVal); err != nil {
			return fmt.Errorf("saving config: %w", err)
		}
	}
}

func runSettings(configPath string) error {
	if _, _, err := initConfig(configPath); err != nil {
		return fmt.Errorf("preparing config: %w", err)
	}

	hasDisplay := os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
	tool, binPath, ok := findSettingsTool(exec.LookPath, hasDisplay)
	if !ok {
		fmt.Printf("No supported GUI tool or text editor found. Please edit the config file manually:\n%s\n", configPath)
		return nil
	}

	if tool == "zenity" {
		if err := runZenitySettings(binPath, configPath); err != nil {
			return err
		}
	} else {
		fmt.Println("Opening default text editor")
		cmd := exec.Command(binPath, configPath)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return err
		}
	}

	if pid, err := getRunningPID(configDir); err == nil {
		if err := syscall.Kill(pid, syscall.SIGHUP); err != nil {
			log.Printf("Warning: failed to send reload signal to PID %d: %v\n", pid, err)
		} else {
			fmt.Printf("Sent reload signal to touchzones (PID %d)\n", pid)
		}
	}
	return nil
}

const latestReleaseURL = "https://api.github.com/repos/ServerDeveloper9447/touchzones/releases/latest"

type githubAsset struct {
	Name               string `json:"name"`
	Digest             string `json:"digest"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type githubRelease struct {
	TagName string        `json:"tag_name"`
	Assets  []githubAsset `json:"assets"`
}

func parseSemver(v string) ([3]int, bool) {
	var out [3]int
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if idx := strings.IndexAny(v, "-+"); idx != -1 {
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	if len(parts) == 0 || len(parts) > 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func isNewerVersion(latestTag, currentVersion string) bool {
	latest, okL := parseSemver(latestTag)
	current, okC := parseSemver(currentVersion)
	if !okL || !okC {
		return false
	}
	for i := range 3 {
		if latest[i] > current[i] {
			return true
		}
		if latest[i] < current[i] {
			return false
		}
	}
	return false
}

func parseChecksumsTxt(body, assetName string) (string, bool) {
	scn := bufio.NewScanner(strings.NewReader(body))
	for scn.Scan() {
		fields := strings.Fields(scn.Text())
		if len(fields) == 2 && fields[1] == assetName && len(fields[0]) == 64 {
			return strings.ToLower(fields[0]), true
		}
	}
	return "", false
}

func httpGetBytes(client *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "touchzones/"+version)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected HTTP status %s from %s", resp.Status, url)
	}
	return io.ReadAll(resp.Body)
}

func resolveExpectedSHA256(client *http.Client, release githubRelease, asset githubAsset) (string, error) {
	if after, ok := strings.CutPrefix(asset.Digest, "sha256:"); ok {
		sum := after
		if len(sum) == 64 {
			return strings.ToLower(sum), nil
		}
	}
	for _, a := range release.Assets {
		if a.Name == "checksums.txt" && a.BrowserDownloadURL != "" {
			body, err := httpGetBytes(client, a.BrowserDownloadURL)
			if err != nil {
				return "", fmt.Errorf("fetching checksums.txt: %w", err)
			}
			if sum, ok := parseChecksumsTxt(string(body), asset.Name); ok {
				return sum, nil
			}
			break
		}
	}
	return "", fmt.Errorf("no sha256 checksum found for %s", asset.Name)
}

func downloadAndVerify(client *http.Client, downloadURL, expectedSHA256 string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, downloadURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "touchzones/"+version)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected HTTP status %s downloading binary", resp.Status)
	}

	tmpFile, err := os.CreateTemp("", "touchzones-update-*")
	if err != nil {
		return "", fmt.Errorf("creating temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmpFile, hasher), resp.Body); err != nil {
		_ = tmpFile.Close()
		return "", fmt.Errorf("downloading binary: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return "", fmt.Errorf("closing temp file: %w", err)
	}

	gotSHA256 := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(gotSHA256, expectedSHA256) {
		return "", fmt.Errorf("checksum mismatch: expected %s, got %s", expectedSHA256, gotSHA256)
	}

	if err := os.Chmod(tmpPath, 0755); err != nil {
		return "", fmt.Errorf("setting executable permissions: %w", err)
	}

	cleanup = false
	return tmpPath, nil
}

func runUpdate(configDir string) error {
	client := &http.Client{Timeout: 5 * time.Second}

	body, err := httpGetBytes(client, latestReleaseURL)
	if err != nil {
		return fmt.Errorf("checking latest release: %w", err)
	}

	var release githubRelease
	if err := json.Unmarshal(body, &release); err != nil {
		return fmt.Errorf("parsing release metadata: %w", err)
	}
	if release.TagName == "" {
		return fmt.Errorf("release metadata missing tag_name")
	}

	if !isNewerVersion(release.TagName, version) {
		fmt.Printf("touchzones is already up to date (version %s)\n", version)
		return nil
	}

	assetName := fmt.Sprintf("touchzones-%s-%s", runtime.GOOS, runtime.GOARCH)
	var targetAsset *githubAsset
	for i := range release.Assets {
		if release.Assets[i].Name == assetName {
			targetAsset = &release.Assets[i]
			break
		}
	}
	if targetAsset == nil || targetAsset.BrowserDownloadURL == "" {
		return fmt.Errorf("no release binary found for %s in %s", assetName, release.TagName)
	}

	expectedSHA256, err := resolveExpectedSHA256(client, release, *targetAsset)
	if err != nil {
		return err
	}

	fmt.Printf("Updating touchzones %s -> %s...\n", version, release.TagName)
	downloadClient := &http.Client{Timeout: 2 * time.Minute}
	tmpPath, err := downloadAndVerify(downloadClient, targetAsset.BrowserDownloadURL, expectedSHA256)
	if err != nil {
		return err
	}
	defer os.Remove(tmpPath)

	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolving current binary path: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}

	var installCmd *exec.Cmd
	if os.Geteuid() == 0 {
		installCmd = exec.Command("install", "-m", "755", tmpPath, exePath)
	} else {
		installCmd = exec.Command("sudo", "install", "-m", "755", tmpPath, exePath)
	}
	installCmd.Stdin = os.Stdin
	installCmd.Stdout = os.Stdout
	installCmd.Stderr = os.Stderr
	if err := installCmd.Run(); err != nil {
		return fmt.Errorf("replacing binary at %s: %w", exePath, err)
	}

	fmt.Printf("Updated touchzones to %s at %s\n", release.TagName, exePath)

	if _, err := getRunningPID(configDir); err == nil {
		_ = killDaemon(configDir)
	}
	return nil
}

func handleAfterSwipe(t *Touch, step, stepH float64, spawner func([]string)) {
	if !t.swiped {
		return
	}
	configMu.RLock()
	var cmd []string
	switch t.zone {
	case ZoneTop:
		if topMode == ModeAfterSwipe && math.Abs(t.acc) >= stepH {
			if t.acc > 0 {
				cmd = cmdTopEdgeRight
			} else {
				cmd = cmdTopEdgeLeft
			}
		}
	case ZoneLeft:
		if leftMode == ModeAfterSwipe && math.Abs(t.acc) >= step {
			if t.acc > 0 {
				cmd = cmdLeftEdgeUp
			} else {
				cmd = cmdLeftEdgeDown
			}
		}
	case ZoneRight:
		if rightMode == ModeAfterSwipe && math.Abs(t.acc) >= step {
			if t.acc > 0 {
				cmd = cmdRightEdgeUp
			} else {
				cmd = cmdRightEdgeDown
			}
		}
	}
	configMu.RUnlock()

	if len(cmd) > 0 {
		spawner(cmd)
	}
}

func loadConfig(path string) error {
	configMu.Lock()
	defer configMu.Unlock()

	exists, err := fileExists(path)
	if err != nil {
		return fmt.Errorf("checking configuration: %w", err)
	}
	if !exists {
		fmt.Printf("[INFO] No config file found at %s. Using built-in defaults.\n\n", path)
		return nil
	}

	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("opening configuration: %w", err)
	}
	defer file.Close()
	scn := bufio.NewScanner(file)
	for scn.Scan() {
		key, val, ok := parseConfigLine(scn.Text())
		if !ok {
			continue
		}

		switch key {
		case "edge":
			if v, err := strconv.ParseFloat(val, 64); err == nil {
				edge = v
			}
		case "top_edge":
			if v, err := strconv.ParseFloat(val, 64); err == nil {
				topEdge = v
			}
		case "max_tap_time":
			if v, err := strconv.ParseFloat(val, 64); err == nil {
				maxTapTime = v
			}
		case "max_double_tap_time":
			if v, err := strconv.ParseFloat(val, 64); err == nil {
				maxDoubleTapTime = v
			}

		case "max_tap_move":
			if v, err := strconv.ParseInt(val, 10, 32); err == nil {
				maxTapMove = int32(v)
			}

		case "step":
			if v, err := strconv.ParseFloat(val, 64); err == nil {
				stepFactor = v
			}

		case "left_mode":
			if m, ok := parseSwipeMode(val); ok {
				leftMode = m
			}
		case "right_mode":
			if m, ok := parseSwipeMode(val); ok {
				rightMode = m
			}
		case "top_mode":
			if m, ok := parseSwipeMode(val); ok {
				topMode = m
			}

		case "left_up":
			cmdLeftEdgeUp = parseCmd(val)
		case "left_down":
			cmdLeftEdgeDown = parseCmd(val)
		case "right_up":
			cmdRightEdgeUp = parseCmd(val)
		case "right_down":
			cmdRightEdgeDown = parseCmd(val)
		case "top_left":
			cmdTopEdgeLeft = parseCmd(val)
		case "top_right":
			cmdTopEdgeRight = parseCmd(val)

		case "tap_4":
			taps[4] = parseCmd(val)
		case "tap_5":
			taps[5] = parseCmd(val)

		case "left_tap":
			cmdLeftTap = parseCmd(val)
		case "left_double_tap":
			cmdLeftDoubleTap = parseCmd(val)
		case "right_tap":
			cmdRightTap = parseCmd(val)
		case "right_double_tap":
			cmdRightDoubleTap = parseCmd(val)
		case "top_tap":
			cmdTopTap = parseCmd(val)
		case "top_double_tap":
			cmdTopDoubleTap = parseCmd(val)
		}
	}
	if err := scn.Err(); err != nil {
		return fmt.Errorf("parsing configuration: %w", err)
	}
	return nil
}

func main() {
	if homeDir == "" {
		fmt.Println("$XDG_CONFIG_HOME and $HOME both are unset")
		os.Exit(1)
	}
	if os.Getenv("XDG_CONFIG_HOME") != "" {
		configDir = path.Join(homeDir, "touchzones")
	} else {
		configDir = path.Join(homeDir, ".config", "touchzones")
	}
	configPath := path.Join(configDir, "touchzones.conf")
	var verFlag, daemon, reload, killFlag bool
	var config string
	flag.BoolVar(&verFlag, "version", false, "")
	flag.BoolVar(&verFlag, "v", false, "")
	flag.StringVar(&config, "config", configPath, "")
	flag.StringVar(&config, "c", configPath, "")
	flag.BoolVar(&daemon, "daemon", false, "")
	flag.BoolVar(&daemon, "d", false, "")
	flag.BoolVar(&reload, "reload", false, "")
	flag.BoolVar(&reload, "r", false, "")
	flag.BoolVar(&killFlag, "kill-daemon", false, "")
	flag.BoolVar(&killFlag, "kill", false, "")
	flag.BoolVar(&killFlag, "k", false, "")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: touchzones [options] [command]\n\nCommands:\n")
		w := tabwriter.NewWriter(os.Stderr, 0, 0, 3, ' ', 0)
		fmt.Fprintf(w, "    init\tCreates or updates the config file at ~/.config/touchzones/touchzones.conf\n")
		fmt.Fprintf(w, "    settings\tOpens config settings in zenity GUI or a terminal editor\n")
		fmt.Fprintf(w, "    update\tChecks for a new release on GitHub and updates the binary\n\n")
		fmt.Fprintf(os.Stderr, "Options:\n")
		fmt.Fprintf(w, "    -c, --config=path/to/file\tUse an alternative config file.\n")
		fmt.Fprintf(w, "    -d, --daemon\tDaemonize the process.\n")
		fmt.Fprintf(w, "    -k, --kill-daemon\tKill running touchzones daemon.\n")
		fmt.Fprintf(w, "    -r, --reload\tReload configuration of running daemon.\n")
		fmt.Fprintf(w, "    -v, --version\tShows touchzones version.\n")
		w.Flush()
	}
	flag.Parse()

	if verFlag {
		fmt.Printf("Version %s\n", version)
		os.Exit(0)
	}

	if killFlag {
		if err := killDaemon(configDir); err != nil {
			log.Fatalf("Error: %v\n", err)
		}
		os.Exit(0)
	}

	if reload {
		pid, err := getRunningPID(configDir)
		if err != nil {
			log.Fatalf("Error: %v\n", err)
		}
		if err := syscall.Kill(pid, syscall.SIGHUP); err != nil {
			log.Fatalf("Failed to send reload signal to PID %d: %v\n", pid, err)
		}
		fmt.Printf("Sent reload signal to touchzones (PID %d)\n", pid)
		os.Exit(0)
	}

	if flag.NArg() > 0 {
		cmd := flag.Arg(0)
		switch cmd {
		case "init":
			if flag.NArg() > 1 {
				log.Fatalf("Unexpected argument for 'init': %s\n", flag.Arg(1))
			}
			added, created, err := initConfig(config)
			if err != nil {
				log.Fatalf("Error initializing config: %v", err)
			}
			if created {
				fmt.Printf("Created config file at %s\n", config)
			} else if added > 0 {
				fmt.Printf("Updated config file at %s (added %d new option(s))\n", config, added)
			} else {
				fmt.Printf("Config file at %s is already up to date\n", config)
			}
			os.Exit(0)
		case "settings":
			if flag.NArg() > 1 {
				log.Fatalf("Unexpected argument for 'settings': %s\n", flag.Arg(1))
			}
			if err := runSettings(config); err != nil {
				log.Fatalf("Error opening settings: %v\n", err)
			}
			os.Exit(0)
		case "update":
			if flag.NArg() > 1 {
				log.Fatalf("Unexpected argument for 'update': %s\n", flag.Arg(1))
			}
			if err := runUpdate(configDir); err != nil {
				log.Fatalf("Update failed: %v\n", err)
			}
			os.Exit(0)
		default:
			log.Fatalf("Unknown command: %s\nRun 'touchzones --help' for usage.\n", cmd)
		}
	}

	if err := loadConfig(config); err != nil {
		log.Fatalf("Error loading config: %v\n", err)
	}

	lockFile, err := acquireLock(configDir)
	if err != nil {
		log.Fatalf("Error: %v\n", err)
	}

	dev, maxX, maxY, err := findTouchpad()
	if err != nil {
		lockFile.Close()
		log.Fatalf("Error finding touchpad: %v", err)
	}

	if daemon {
		dev.Close()
		lockFile.Close()
		daemonize()
	}

	defer lockFile.Close()
	defer dev.Close()

	name, _ := dev.Name()
	fmt.Printf("Using touchpad: %s (%s), X max: %.0f, Y max: %.0f\n", name, dev.Path(), maxX, maxY)

	var step, stepH float64
	configMu.Lock()
	step = maxY * stepFactor
	stepH = maxX * stepFactor
	configMu.Unlock()

	edgeTapDetector := newEdgeTapDetector(spawn)

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for sig := range sigChan {
			switch sig {
			case syscall.SIGHUP:
				log.Println("[INFO] SIGHUP received, reloading configuration...")
				if err := loadConfig(config); err != nil {
					log.Printf("[WARN] Failed to reload config: %v (keeping current settings)\n", err)
					continue
				}
				configMu.Lock()
				step = maxY * stepFactor
				stepH = maxX * stepFactor
				configMu.Unlock()
				log.Println("[INFO] Configuration reloaded successfully")
			case os.Interrupt, syscall.SIGTERM:
				edgeTapDetector.Reset()
				dev.Close()
				lockFile.Close()
				os.Exit(0)
			}
		}
	}()

	slot := int32(0)
	touches := make(map[int32]*Touch)

	var (
		tapStart         float64
		hasTap           bool
		tapPeak          int
		tapMoved         bool
		sliderFired      bool
		maxActiveTouches int
		lastTouchZone    Zone = ZoneUndecided
	)

	for {
		ev, err := dev.ReadOne()
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			log.Fatalf("Error reading evdev event: %v", err)
		}

		switch ev.Type {
		case evdev.EV_ABS:
			switch ev.Code {
			case evdev.ABS_MT_SLOT:
				slot = ev.Value

			case evdev.ABS_MT_TRACKING_ID:
				if ev.Value == -1 {
					if t, ok := touches[slot]; ok {
						lastTouchZone = t.zone
						configMu.RLock()
						curStep := step
						curStepH := stepH
						configMu.RUnlock()
						handleAfterSwipe(t, curStep, curStepH, spawn)
					}
					delete(touches, slot)
				} else {
					touches[slot] = &Touch{
						zone: ZoneUndecided,
					}
					if len(touches) > maxActiveTouches {
						maxActiveTouches = len(touches)
					}
					if len(touches) > 1 {
						lastTouchZone = ZoneNone
						for _, t := range touches {
							t.zone = ZoneNone
						}
					}
				}

			case evdev.ABS_MT_POSITION_X:
				t, ok := touches[slot]
				if !ok {
					break
				}
				configMu.RLock()
				curMaxTapMove := maxTapMove
				curStepH := stepH
				curTopMode := topMode
				cmdRight := cmdTopEdgeRight
				cmdLeft := cmdTopEdgeLeft
				configMu.RUnlock()

				if !t.hasX0 {
					t.x0 = ev.Value
					t.hasX0 = true
				} else if absInt32(ev.Value-t.x0) > curMaxTapMove {
					tapMoved = true
					edgeTapDetector.FlushPending()
				}
				decideZone(t, maxX, maxY)
				if maxActiveTouches <= 1 && t.zone != ZoneUndecided {
					lastTouchZone = t.zone
				}
				if t.zone == ZoneTop && t.hasLast {
					t.acc += float64(ev.Value) - t.last
					t.last = float64(ev.Value)
					if curTopMode == ModeWhileSwiping {
						for math.Abs(t.acc) >= curStepH {
							sliderFired = true
							edgeTapDetector.FlushPending()
							if t.acc > 0 {
								spawn(cmdRight)
								t.acc -= curStepH
							} else {
								spawn(cmdLeft)
								t.acc += curStepH
							}
						}
					} else if math.Abs(t.acc) >= curStepH && tapMoved {
						t.swiped = true
						sliderFired = true
						edgeTapDetector.FlushPending()
					}
				}

			case evdev.ABS_MT_POSITION_Y:
				t, ok := touches[slot]
				if !ok {
					break
				}
				configMu.RLock()
				curMaxTapMove := maxTapMove
				curStep := step
				curLeftMode := leftMode
				curRightMode := rightMode
				leftUp := cmdLeftEdgeUp
				leftDown := cmdLeftEdgeDown
				rightUp := cmdRightEdgeUp
				rightDown := cmdRightEdgeDown
				configMu.RUnlock()

				if !t.hasY0 {
					t.y0 = ev.Value
					t.hasY0 = true
				} else if absInt32(ev.Value-t.y0) > curMaxTapMove {
					tapMoved = true
					edgeTapDetector.FlushPending()
				}
				decideZone(t, maxX, maxY)
				if maxActiveTouches <= 1 && t.zone != ZoneUndecided {
					lastTouchZone = t.zone
				}
				if (t.zone == ZoneLeft || t.zone == ZoneRight) && t.hasLast {
					t.acc += t.last - float64(ev.Value)
					t.last = float64(ev.Value)
					mode := curLeftMode
					upCmd, downCmd := leftUp, leftDown
					if t.zone == ZoneRight {
						mode = curRightMode
						upCmd, downCmd = rightUp, rightDown
					}
					if mode == ModeWhileSwiping {
						for math.Abs(t.acc) >= curStep {
							sliderFired = true
							edgeTapDetector.FlushPending()
							if t.acc > 0 {
								spawn(upCmd)
								t.acc -= curStep
							} else {
								spawn(downCmd)
								t.acc += curStep
							}
						}
					} else if math.Abs(t.acc) >= curStep && tapMoved {
						t.swiped = true
						sliderFired = true
						edgeTapDetector.FlushPending()
					}
				}
			}

		case evdev.EV_KEY:
			now := float64(ev.Time.Sec) + float64(ev.Time.Usec)/1e6
			if ev.Code == evdev.BTN_TOUCH {
				if ev.Value != 0 {
					tapStart = now
					hasTap = true
					tapPeak = 0
					tapMoved = false
					sliderFired = false
					maxActiveTouches = len(touches)
					lastTouchZone = ZoneUndecided
				} else if hasTap {
					configMu.RLock()
					curMaxTapTime := maxTapTime
					cmd, ok := taps[tapPeak]
					configMu.RUnlock()

					if (now-tapStart) < curMaxTapTime && !tapMoved && !sliderFired {
						if ok && len(cmd) > 0 {
							spawn(cmd)
						} else if (tapPeak == 1 || tapPeak == 0) && maxActiveTouches <= 1 {
							z := lastTouchZone
							if z == ZoneUndecided && len(touches) == 1 {
								for _, t := range touches {
									z = t.zone
									break
								}
							}
							if z == ZoneLeft || z == ZoneRight || z == ZoneTop {
								edgeTapDetector.HandleTap(z, now)
							}
						}
					}
					hasTap = false
				}
			} else if ev.Value != 0 && hasTap {
				if count, ok := fingerCodes[ev.Code]; ok {
					if count > tapPeak {
						tapPeak = count
					}
					if count > maxActiveTouches {
						maxActiveTouches = count
					}
					if count > 1 {
						lastTouchZone = ZoneNone
					}
				}
			}
		}
	}
}
