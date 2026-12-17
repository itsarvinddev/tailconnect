package display

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"strconv"
	"strings"
)

func parseVDDConfiguredCount(data []byte) (int, error) {
	if len(data) > 512<<10 {
		return 0, errors.New("virtual driver configuration too large")
	}
	decoder := xml.NewDecoder(bytes.NewReader(data))
	count := -1
	var stack []string
	for {
		token, e := decoder.Token()
		if e == io.EOF {
			break
		}
		if e != nil {
			return 0, e
		}
		switch elem := token.(type) {
		case xml.StartElement:
			if elem.Name.Local == "count" && len(stack) > 0 && stack[len(stack)-1] == "monitors" {
				if count >= 0 {
					return 0, errors.New("ambiguous virtual driver output count")
				}
				var value string
				if e = decoder.DecodeElement(&value, &elem); e != nil {
					return 0, e
				}
				count, e = strconv.Atoi(strings.TrimSpace(value))
				if e != nil || count < 0 || count > 16 {
					return 0, errors.New("invalid virtual driver output count")
				}
				continue
			}
			stack = append(stack, elem.Name.Local)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
	if count < 0 {
		return 0, errors.New("virtual driver configured output count unavailable")
	}
	return count, nil
}

// MttVDD SETDISPLAYCOUNT sets a global output count rather than adding or removing individual displays, so refuse mutation whenever configured outputs are disabled or missing.
func safeVDDBase(configured int, s Status) bool {
	return configured >= 0 && configured < maxVirtualDisplays && countVirtual(s) == configured
}
func countVirtual(s Status) int {
	n := 0
	for _, d := range s.Displays {
		if d.Virtual {
			n++
		}
	}
	return n
}

// SETDISPLAYCOUNT renumbers GDI device names (\\.\DISPLAYn), while DISPLAY_DEVICE.DeviceKey remains stable per adapter output slot.
func displayStableID(d Display) string {
	if k := strings.TrimSpace(d.stableKey); k != "" {
		return strings.ToLower(k)
	}
	return strings.ToLower(strings.TrimSpace(d.ID))
}

func addedVDDOutput(before, after Status, base int) (Display, bool) {
	if countVirtual(before) != base || countVirtual(after) != base+1 {
		return Display{}, false
	}
	old := map[string]bool{}
	for _, d := range before.Displays {
		if d.Virtual {
			old[displayStableID(d)] = false
		}
	}
	var added Display
	for _, d := range after.Displays {
		if !d.Virtual {
			continue
		}
		id := displayStableID(d)
		if _, ok := old[id]; ok {
			old[id] = true
		} else {
			if added.ID != "" {
				return Display{}, false
			}
			added = d
		}
	}
	for _, present := range old {
		if !present {
			return Display{}, false
		}
	}
	return added, added.ID != ""
}

func isMttVDD(name, id string) bool {
	desc := strings.ToLower(strings.TrimSpace(name))
	devID := strings.ToLower(strings.TrimSpace(id))
	if strings.Contains(devID, "mttvdd") || strings.Contains(desc, "mttvdd") {
		return true
	}
	if strings.Contains(desc, "virtual display driver by mikethetech") ||
		strings.Contains(desc, "virtual display driver by mtt") ||
		strings.Contains(desc, "mtt virtual") {
		return true
	}
	if strings.Contains(devID, "iddcx") && (strings.Contains(devID, "mtt") || strings.Contains(desc, "mikethetech") || strings.Contains(desc, "mtt")) {
		return true
	}
	return false
}

func hasDisplayID(s Status, id string) bool {
	for _, d := range s.Displays {
		if strings.EqualFold(d.ID, id) {
			return true
		}
	}
	return false
}

func hasDisplayStableID(s Status, stableID string) bool {
	if stableID == "" {
		return false
	}
	for _, d := range s.Displays {
		if d.Virtual && displayStableID(d) == stableID {
			return true
		}
	}
	return false
}
