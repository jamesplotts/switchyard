package modinfo

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Dependencies represents Railroader 0.6+ (MoW) Info.json dependencies.
type Dependencies struct {
	Required     []string `json:"required,omitempty"`
	Optional     []string `json:"optional,omitempty"`
	Incompatible []string `json:"incompatible,omitempty"`
}

// LoadOrder represents Railroader 0.6+ load ordering hints.
type LoadOrder struct {
	Before []string `json:"before,omitempty"`
	After  []string `json:"after,omitempty"`
}

// Info represents a Railroader mod manifest (Info.json).
type Info struct {
	Identifier   string       `json:"identifier"`
	ID           string       `json:"id,omitempty"` // Legacy fallback
	Version      string       `json:"version"`
	Name         string       `json:"name"`
	Author       string       `json:"author,omitempty"`
	URL          string       `json:"url,omitempty"`
	License      string       `json:"license,omitempty"`
	Description  string       `json:"description,omitempty"`
	Scope        string       `json:"scope,omitempty"`
	Assemblies   []string     `json:"assemblies,omitempty"`
	Dependencies Dependencies `json:"dependencies,omitempty"`
	Load         LoadOrder    `json:"load,omitempty"`
}

// EffectiveID returns identifier or legacy id.
func (i Info) EffectiveID() string {
	if strings.TrimSpace(i.Identifier) != "" {
		return strings.TrimSpace(i.Identifier)
	}
	return strings.TrimSpace(i.ID)
}

// IsDLL returns true if the mod declares any .dll assemblies.
func (i Info) IsDLL() bool {
	return len(i.Assemblies) > 0
}

// InstalledMod describes a mod folder discovered inside Railroader's Mods directory.
type InstalledMod struct {
	FolderName string `json:"folderName"`
	FullPath   string `json:"fullPath"`
	Info       Info   `json:"info"`
	HasDLL     bool   `json:"hasDll"`
	ManagedBy  string `json:"managedBy,omitempty"` // Switchyard source ID if tracked
}

// DepStatus describes whether a dependency is satisfied in the Mods directory.
type DepStatus struct {
	Raw               string `json:"raw"`
	Identifier        string `json:"identifier"`
	Constraint        string `json:"constraint,omitempty"`
	InstalledVer      string `json:"installedVersion,omitempty"`
	Satisfied         bool   `json:"satisfied"`
	IsGame            bool   `json:"isGame,omitempty"`
	Action            string `json:"action,omitempty"`            // "none", "enable", "install", "update", "install_repo", "nexus", "search"
	TargetModID       string `json:"targetModId,omitempty"`       // matching registered Switchyard mod ID if any
	TargetName        string `json:"targetName,omitempty"`        // friendly mod name from site catalog or repo-map
	TargetRepoURL     string `json:"targetRepoUrl,omitempty"`     // Git repo URL for 1-click register & install
	TargetAssetFilter string `json:"targetAssetFilter,omitempty"` // optional asset filter for multi-mod repos
	TargetSiteURL     string `json:"targetSiteUrl,omitempty"`     // railroadermods.com mod page URL
	TargetNexusURL    string `json:"targetNexusUrl,omitempty"`    // passive Nexus Mods page URL
}

// ConflictStatus describes an incompatible mod currently active in the Mods directory.
type ConflictStatus struct {
	Raw          string `json:"raw"`
	Identifier   string `json:"identifier"`
	Constraint   string `json:"constraint,omitempty"`
	InstalledVer string `json:"installedVersion,omitempty"`
	ModName      string `json:"modName,omitempty"`
	FolderName   string `json:"folderName,omitempty"`
	Active       bool   `json:"active"`
}

// ReverseDep describes an enabled mod that depends on a target mod identifier.
type ReverseDep struct {
	ModName            string `json:"modName"`
	Identifier         string `json:"identifier"`
	FolderName         string `json:"folderName"`
	Constraint         string `json:"constraint,omitempty"`
	WouldBreakOnUpdate bool   `json:"wouldBreakOnUpdate,omitempty"`
}

// ParseFile reads and parses an Info.json file (stripping UTF-8 BOM if present).
func ParseFile(path string) (Info, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Info{}, err
	}
	return ParseBytes(raw)
}

// ParseBytes parses Info.json content.
func ParseBytes(raw []byte) (Info, error) {
	// Strip UTF-8 BOM if present.
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		raw = raw[3:]
	}
	var info Info
	if err := json.Unmarshal(raw, &info); err != nil {
		return Info{}, err
	}
	if info.Identifier == "" && info.ID != "" {
		info.Identifier = info.ID
	}
	return info, nil
}

// ScanModsDir scans the Railroader Mods folder for installed mods containing Info.json.
func ScanModsDir(modsDir string) ([]InstalledMod, error) {
	if strings.TrimSpace(modsDir) == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(modsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []InstalledMod{}, nil
		}
		return nil, err
	}

	var result []InstalledMod
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		folderPath := filepath.Join(modsDir, name)
		infoPath := findInfoJSON(folderPath)
		if infoPath == "" {
			continue
		}
		info, err := ParseFile(infoPath)
		if err != nil {
			continue
		}
		hasDLL := info.IsDLL()
		if !hasDLL {
			// Also check if any .dll exists directly in the folder.
			if subEntries, err := os.ReadDir(folderPath); err == nil {
				for _, se := range subEntries {
					if !se.IsDir() && strings.HasSuffix(strings.ToLower(se.Name()), ".dll") {
						hasDLL = true
						break
					}
				}
			}
		}
		result = append(result, InstalledMod{
			FolderName: name,
			FullPath:   folderPath,
			Info:       info,
			HasDLL:     hasDLL,
		})
	}
	return result, nil
}

func findInfoJSON(dir string) string {
	// Check Railroader 0.6+ Info.json first, then legacy Definition.json fallback.
	for _, target := range []string{"Info.json", "Definition.json"} {
		direct := filepath.Join(dir, target)
		if st, err := os.Stat(direct); err == nil && !st.IsDir() {
			return direct
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, target := range []string{"Info.json", "Definition.json"} {
		for _, e := range entries {
			if !e.IsDir() && strings.EqualFold(e.Name(), target) {
				return filepath.Join(dir, e.Name())
			}
		}
	}
	return ""
}

// NormalizeVersion strips leading "v"/"V" and whitespace.
func NormalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > 1 && (v[0] == 'v' || v[0] == 'V') && v[1] >= '0' && v[1] <= '9' {
		v = v[1:]
	}
	return v
}

type parsedVer struct {
	nums       []int
	prerelease string
	valid      bool
}

var semverRe = regexp.MustCompile(`^(\d+(?:\.\d+)*)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)

func parseVersion(v string) parsedVer {
	norm := NormalizeVersion(v)
	m := semverRe.FindStringSubmatch(norm)
	if m == nil {
		return parsedVer{valid: false}
	}
	parts := strings.Split(m[1], ".")
	nums := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return parsedVer{valid: false}
		}
		nums = append(nums, n)
	}
	return parsedVer{
		nums:       nums,
		prerelease: m[2],
		valid:      true,
	}
}

// CompareVersions compares two version strings (e.g., "v0.2.13" vs "0.2.12").
// Returns -1 if a < b, 0 if a == b, +1 if a > b.
func CompareVersions(a, b string) int {
	na := NormalizeVersion(a)
	nb := NormalizeVersion(b)
	if na == nb {
		return 0
	}
	pa := parseVersion(na)
	pb := parseVersion(nb)
	if !pa.valid || !pb.valid {
		if na < nb {
			return -1
		}
		if na > nb {
			return 1
		}
		return 0
	}

	maxLen := len(pa.nums)
	if len(pb.nums) > maxLen {
		maxLen = len(pb.nums)
	}
	for i := 0; i < maxLen; i++ {
		va, vb := 0, 0
		if i < len(pa.nums) {
			va = pa.nums[i]
		}
		if i < len(pb.nums) {
			vb = pb.nums[i]
		}
		if va < vb {
			return -1
		}
		if va > vb {
			return 1
		}
	}

	// Prerelease has lower precedence than normal release (1.0.0-alpha < 1.0.0).
	if pa.prerelease == pb.prerelease {
		return 0
	}
	if pa.prerelease == "" {
		return 1
	}
	if pb.prerelease == "" {
		return -1
	}
	return comparePrerelease(pa.prerelease, pb.prerelease)
}

func comparePrerelease(a, b string) int {
	pa := strings.Split(a, ".")
	pb := strings.Split(b, ".")
	minLen := len(pa)
	if len(pb) < minLen {
		minLen = len(pb)
	}
	for i := 0; i < minLen; i++ {
		if pa[i] == pb[i] {
			continue
		}
		na, errA := strconv.Atoi(pa[i])
		nb, errB := strconv.Atoi(pb[i])
		if errA == nil && errB == nil {
			if na < nb {
				return -1
			}
			return 1
		}
		if errA == nil {
			return -1 // numeric identifiers have lower precedence than non-numeric
		}
		if errB == nil {
			return 1
		}
		if pa[i] < pb[i] {
			return -1
		}
		return 1
	}
	if len(pa) < len(pb) {
		return -1
	}
	if len(pa) > len(pb) {
		return 1
	}
	return 0
}

// IsNewer returns true if latest is strictly newer than installed (or different for commit-based versions).
func IsNewer(installed, latest string) bool {
	ni := NormalizeVersion(installed)
	nl := NormalizeVersion(latest)
	if nl == "" {
		return false
	}
	if ni == "" {
		return true
	}
	if ni == nl {
		return false
	}
	pi := parseVersion(ni)
	pl := parseVersion(nl)
	if pi.valid && pl.valid {
		return CompareVersions(ni, nl) < 0
	}
	// Commit-based or arbitrary tag strings: treat any difference as an update.
	return ni != nl
}

var depRe = regexp.MustCompile(`^([^\s<>=!]+)(?:\s*(==|>=|<=|>|<|=)\s*([^\s]+))?$`)

// ParseDepSpec splits a Railroader dependency entry like "bmr/east-whittier-yard ==0.2.16"
// into (identifier, operator, version).
func ParseDepSpec(raw string) (id, op, ver string, ok bool) {
	m := depRe.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return "", "", "", false
	}
	return m[1], m[2], m[3], true
}

// SatisfiesConstraint checks whether version matches (op, constraintVer).
// If op or constraintVer is empty, any non-empty version satisfies it.
func SatisfiesConstraint(version, op, constraintVer string) bool {
	if op == "" || constraintVer == "" {
		return true
	}
	if strings.TrimSpace(version) == "" {
		return false
	}
	cmp := CompareVersions(version, constraintVer)
	switch op {
	case "==", "=":
		return cmp == 0
	case ">=":
		return cmp >= 0
	case "<=":
		return cmp <= 0
	case ">":
		return cmp > 0
	case "<":
		return cmp < 0
	default:
		return true
	}
}

// EvaluateDependencies checks a mod's required or optional dependencies against installed mods.
func EvaluateDependencies(deps []string, installed []InstalledMod) []DepStatus {
	byID := make(map[string]InstalledMod, len(installed))
	for _, m := range installed {
		id := strings.ToLower(m.Info.EffectiveID())
		if id != "" {
			byID[id] = m
		}
	}

	out := make([]DepStatus, 0, len(deps))
	for _, raw := range deps {
		rawTrim := strings.TrimSpace(raw)
		if rawTrim == "" {
			continue
		}
		id, op, ver, ok := ParseDepSpec(rawTrim)
		if !ok {
			out = append(out, DepStatus{Raw: rawTrim, Identifier: rawTrim, Satisfied: false})
			continue
		}
		constraint := ""
		if op != "" {
			constraint = op + ver
		}
		if strings.EqualFold(id, "rr/game") {
			out = append(out, DepStatus{
				Raw:        rawTrim,
				Identifier: id,
				Constraint: constraint,
				Satisfied:  true,
				IsGame:     true,
			})
			continue
		}
		inst, found := byID[strings.ToLower(id)]
		if !found {
			out = append(out, DepStatus{
				Raw:        rawTrim,
				Identifier: id,
				Constraint: constraint,
				Satisfied:  false,
			})
			continue
		}
		out = append(out, DepStatus{
			Raw:          rawTrim,
			Identifier:   id,
			Constraint:   constraint,
			InstalledVer: inst.Info.Version,
			Satisfied:    SatisfiesConstraint(inst.Info.Version, op, ver),
		})
	}
	return out
}

// EvaluateIncompatible checks a mod's incompatible list against active mods in Railroader/Mods.
func EvaluateIncompatible(incompat []string, installed []InstalledMod) []ConflictStatus {
	if len(incompat) == 0 {
		return nil
	}
	byID := make(map[string]InstalledMod, len(installed))
	for _, m := range installed {
		id := strings.ToLower(m.Info.EffectiveID())
		if id != "" {
			byID[id] = m
		}
	}

	out := make([]ConflictStatus, 0, len(incompat))
	for _, raw := range incompat {
		rawTrim := strings.TrimSpace(raw)
		if rawTrim == "" {
			continue
		}
		id, op, ver, ok := ParseDepSpec(rawTrim)
		if !ok {
			continue
		}
		constraint := ""
		if op != "" {
			constraint = op + ver
		}
		inst, found := byID[strings.ToLower(id)]
		active := found && SatisfiesConstraint(inst.Info.Version, op, ver)
		name := inst.Info.Name
		if name == "" {
			name = inst.FolderName
		}
		out = append(out, ConflictStatus{
			Raw:          rawTrim,
			Identifier:   id,
			Constraint:   constraint,
			InstalledVer: inst.Info.Version,
			ModName:      name,
			FolderName:   inst.FolderName,
			Active:       active,
		})
	}
	return out
}

// FindReverseDependencies scans all installed active mods to find any that require targetID.
// If proposedNewVer is non-empty, WouldBreakOnUpdate is set true when proposedNewVer violates that dependent's constraint.
func FindReverseDependencies(targetID, proposedNewVer string, installed []InstalledMod) []ReverseDep {
	targetID = strings.ToLower(strings.TrimSpace(targetID))
	if targetID == "" {
		return nil
	}

	var out []ReverseDep
	for _, im := range installed {
		depModID := strings.ToLower(im.Info.EffectiveID())
		if depModID == targetID {
			continue
		}
		for _, raw := range im.Info.Dependencies.Required {
			id, op, ver, ok := ParseDepSpec(raw)
			if !ok || strings.ToLower(id) != targetID {
				continue
			}
			constraint := ""
			if op != "" {
				constraint = op + ver
			}
			wouldBreak := false
			if strings.TrimSpace(proposedNewVer) != "" && op != "" && ver != "" {
				wouldBreak = !SatisfiesConstraint(proposedNewVer, op, ver)
			}
			name := im.Info.Name
			if name == "" {
				name = im.FolderName
			}
			out = append(out, ReverseDep{
				ModName:            name,
				Identifier:         im.Info.EffectiveID(),
				FolderName:         im.FolderName,
				Constraint:         constraint,
				WouldBreakOnUpdate: wouldBreak,
			})
			break
		}
	}
	return out
}
