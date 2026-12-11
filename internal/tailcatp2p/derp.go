package tailcatp2p

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"

	"tailscale.com/tailcfg"
)

// resolveDERPSource interprets a user-supplied custom DERP map specification:
//   - empty string: use tailcat's default DERP map URL (tailcat.dev)
//   - http:// or https:// URL: pass through as tailcat DERPMapURL
//   - local file path: read JSON containing either a tailcfg.DERPMap or a single
//     tailcfg.DERPRegion and return its primary DERPRegion directly.
func resolveDERPSource(spec string) (derpMapURL string, region *tailcfg.DERPRegion, err error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return "", nil, nil
	}
	if strings.Contains(trimmed, "://") {
		u, parseErr := url.Parse(trimmed)
		if parseErr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return "", nil, fmt.Errorf("invalid DERP map URL %q: must be an http:// or https:// URL", trimmed)
		}
		return u.String(), nil, nil
	}

	raw, readErr := os.ReadFile(trimmed)
	if readErr != nil {
		return "", nil, fmt.Errorf("read DERP map file %q: %w", trimmed, readErr)
	}
	reg, parseErr := parseDERPRegionJSON(raw)
	if parseErr != nil {
		return "", nil, fmt.Errorf("parse DERP map file %q: %w", trimmed, parseErr)
	}
	return "", reg, nil
}

func parseDERPRegionJSON(raw []byte) (*tailcfg.DERPRegion, error) {
	var dm tailcfg.DERPMap
	if err := json.Unmarshal(raw, &dm); err == nil && len(dm.Regions) > 0 {
		ids := make([]int, 0, len(dm.Regions))
		for id, r := range dm.Regions {
			if r != nil && len(r.Nodes) > 0 {
				ids = append(ids, int(id))
			}
		}
		if len(ids) == 0 {
			return nil, errors.New("DERP map contains no usable regions with nodes")
		}
		sort.Ints(ids)
		chosen := dm.Regions[tailcfg.DERPRegionID(ids[0])]
		if chosen.RegionID == 0 {
			chosen.RegionID = tailcfg.DERPRegionID(ids[0])
		}
		if chosen.RegionID == 0 {
			chosen.RegionID = 1
		}
		return chosen, nil
	}

	var single tailcfg.DERPRegion
	if err := json.Unmarshal(raw, &single); err == nil && len(single.Nodes) > 0 {
		if single.RegionID == 0 {
			single.RegionID = 1
		}
		return &single, nil
	}
	return nil, errors.New("JSON must contain a Tailscale DERPMap (with Regions) or a DERPRegion (with Nodes)")
}

func formatDERPRegionLabel(r *tailcfg.DERPRegion) string {
	if r == nil {
		return ""
	}
	code := strings.TrimSpace(r.RegionCode)
	name := strings.TrimSpace(r.RegionName)
	nodeHost := ""
	if len(r.Nodes) > 0 {
		nodeHost = strings.TrimSpace(r.Nodes[0].HostName)
	}
	isSyntheticNumericCode := code != "" && strings.Trim(code, "0123456789") == ""
	switch {
	case code != "" && !isSyntheticNumericCode && name != "" && !strings.EqualFold(code, name):
		return fmt.Sprintf("%s (%s)", name, code)
	case name != "":
		return name
	case code != "" && !isSyntheticNumericCode:
		return code
	case nodeHost != "":
		return nodeHost
	case r.RegionID != 0:
		return fmt.Sprintf("region-%d", r.RegionID)
	default:
		return ""
	}
}
