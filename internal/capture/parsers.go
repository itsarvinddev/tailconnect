package capture

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	xrandrConnectedRe = regexp.MustCompile(`^(\S+)\s+connected\s*(primary\s+)?(\d+)x(\d+)\+(\d+)\+(\d+)`)
	pwNodeHeaderRe    = regexp.MustCompile(`id\s+(\d+),\s+type\s+PipeWire:Interface:Node`)
	pwPIDRe           = regexp.MustCompile(`application\.process\.id\s*=\s*"?(\d+)"?`)
	pwAppNameRe       = regexp.MustCompile(`application\.name\s*=\s*"([^"]+)"`)
	pwMediaClassRe    = regexp.MustCompile(`media\.class\s*=\s*"([^"]+)"`)
)

// PipeWireNode describes a parsed PipeWire graph node for audio echo exclusion.
type PipeWireNode struct {
	ID         string
	PID        int
	AppName    string
	MediaClass string
}

// ParseXrandrOutput extracts active displays (including virtual desktop X/Y
// offsets) from `xrandr --query` stdout.
func ParseXrandrOutput(raw string) []DisplayInfo {
	var displays []DisplayInfo
	idx := 0
	for _, line := range strings.Split(raw, "\n") {
		m := xrandrConnectedRe.FindStringSubmatch(strings.TrimSpace(line))
		if len(m) != 7 {
			continue
		}
		w, _ := strconv.Atoi(m[3])
		h, _ := strconv.Atoi(m[4])
		x, _ := strconv.Atoi(m[5])
		y, _ := strconv.Atoi(m[6])
		if w <= 0 || h <= 0 {
			continue
		}
		displays = append(displays, DisplayInfo{
			ID:      fmt.Sprintf("display-%d", idx),
			Name:    m[1],
			X:       x,
			Y:       y,
			Width:   w,
			Height:  h,
			Scale:   1.0,
			Primary: strings.TrimSpace(m[2]) == "primary" || idx == 0,
		})
		idx++
	}
	return displays
}

// FindDisplayByID returns the matching DisplayInfo for displayID, falling back
// to the primary display or the first available display.
func FindDisplayByID(displays []DisplayInfo, displayID string) (DisplayInfo, bool) {
	if len(displays) == 0 {
		return DisplayInfo{}, false
	}
	id := strings.TrimSpace(displayID)
	if id != "" {
		for _, d := range displays {
			if d.ID == id {
				return d, true
			}
		}
	}
	for _, d := range displays {
		if d.Primary {
			return d, true
		}
	}
	return displays[0], true
}

// ParsePipeWireNodes parses `pw-cli ls Node` output to locate playback nodes
// belonging to excluded PIDs (such as TailConnect's own Meet audio output).
func ParsePipeWireNodes(raw string) []PipeWireNode {
	var (
		nodes   []PipeWireNode
		current *PipeWireNode
	)
	flush := func() {
		if current != nil && current.ID != "" {
			nodes = append(nodes, *current)
		}
		current = nil
	}

	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if m := pwNodeHeaderRe.FindStringSubmatch(trimmed); len(m) == 2 {
			flush()
			current = &PipeWireNode{ID: m[1]}
			continue
		}
		if current == nil {
			continue
		}
		if m := pwPIDRe.FindStringSubmatch(trimmed); len(m) == 2 {
			current.PID, _ = strconv.Atoi(m[1])
		} else if m := pwAppNameRe.FindStringSubmatch(trimmed); len(m) == 2 {
			current.AppName = m[1]
		} else if m := pwMediaClassRe.FindStringSubmatch(trimmed); len(m) == 2 {
			current.MediaClass = m[1]
		}
	}
	flush()
	return nodes
}

// FilterExcludedPipeWireNodeIDs returns PipeWire node IDs whose PID is in excludedPIDs.
func FilterExcludedPipeWireNodeIDs(nodes []PipeWireNode, excludedPIDs []int) []string {
	pidSet := make(map[int]struct{}, len(excludedPIDs))
	for _, pid := range excludedPIDs {
		pidSet[pid] = struct{}{}
	}
	var excluded []string
	for _, node := range nodes {
		if _, match := pidSet[node.PID]; match {
			excluded = append(excluded, node.ID)
		}
	}
	return excluded
}

// ParseDarwinDisplaysJSON parses `system_profiler SPDisplaysDataType -json` output.
func ParseDarwinDisplaysJSON(raw []byte) []DisplayInfo {
	var doc struct {
		SPDisplaysDataType []struct {
			NDrvs []struct {
				Name       string `json:"_name"`
				Resolution string `json:"_spdisplays_resolution"`
				Pixels     string `json:"_spdisplays_pixels"`
				Main       string `json:"spdisplays_main"`
			} `json:"spdisplays_ndrvs"`
		} `json:"SPDisplaysDataType"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}

	resRe := regexp.MustCompile(`(\d+)\s*x\s*(\d+)`)
	var out []DisplayInfo
	idx := 0
	for _, gpu := range doc.SPDisplaysDataType {
		for _, disp := range gpu.NDrvs {
			w, h := 1920, 1080
			scale := 1.0
			if m := resRe.FindStringSubmatch(disp.Pixels); len(m) == 3 {
				w, _ = strconv.Atoi(m[1])
				h, _ = strconv.Atoi(m[2])
			} else if m := resRe.FindStringSubmatch(disp.Resolution); len(m) == 3 {
				w, _ = strconv.Atoi(m[1])
				h, _ = strconv.Atoi(m[2])
			}
			if strings.Contains(strings.ToLower(disp.Resolution), "retina") {
				scale = 2.0
			}
			name := strings.TrimSpace(disp.Name)
			if name == "" {
				name = fmt.Sprintf("Display %d", idx+1)
			}
			out = append(out, DisplayInfo{
				ID:      fmt.Sprintf("display-%d", idx),
				Name:    name,
				Width:   w,
				Height:  h,
				Scale:   scale,
				Primary: disp.Main == "spdisplays_yes" || idx == 0,
			})
			idx++
		}
	}
	return out
}
