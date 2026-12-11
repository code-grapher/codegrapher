package intelligence

// This file holds the review-packet code path for reports that carry no formal
// (model) evidence. The three functions below are copied VERBATIM from
// origin/main at commit 2b89039d6a643fde23aed066619f5c7d69d1f61d
// (intelligence/review_packet.go: evaluateRehearseStatus, isUnapprovedEvidence,
// reviewPacketCacheKey); only the names gained a "Legacy" suffix. Do not edit
// them: reports without formal evidence must behave exactly as on that commit
// (string-path matching, per-file last-row-wins, case labels ignored, unknown
// evidence classes as on main, v2 cache key). TestLegacyFunctionsUnchanged
// pins their text.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func evaluateRehearseStatusLegacy(
	projectRoot, headSHA, currentHEAD string,
	worktreeDirty bool,
	discovered []discoveredScenario,
	changedFiles []ChangedFileDiff,
	impactedSlugs, impactedACRefs, impactedFlowIDs []string,
) (ReviewRehearseSummary, []string) {
	discoveredPaths := make([]string, 0, len(discovered))
	for _, sc := range discovered {
		discoveredPaths = append(discoveredPaths, sc.File)
	}

	summary := ReviewRehearseSummary{
		OverallStatus:   "missing",
		DiscoveredFiles: discoveredPaths,
	}

	var matched []discoveredScenario
	matchedByMap := map[string][]string{}
	for _, sc := range discovered {
		var reasons []string
		for _, v := range sc.Verifies {
			for _, slug := range impactedSlugs {
				if strings.Contains(v, slug) {
					reasons = appendUniqueString(reasons, "slug:"+slug)
				}
			}
			for _, ac := range impactedACRefs {
				if strings.Contains(v, ac) || strings.HasSuffix(v, "#"+ac) {
					reasons = appendUniqueString(reasons, "ac:"+ac)
				}
			}
		}
		for _, slug := range impactedSlugs {
			if strings.Contains(sc.File, "/"+slug+"/_tests/") {
				reasons = appendUniqueString(reasons, "feature_dir:"+slug)
			}
		}
		for _, fid := range impactedFlowIDs {
			if fid != "" && strings.Contains(sc.Body, fid) {
				reasons = appendUniqueString(reasons, "flow:"+fid)
			}
		}
		for _, cf := range changedFiles {
			if cf.Path != "" && (sc.File == cf.Path || strings.Contains(sc.Body, cf.Path)) {
				reasons = appendUniqueString(reasons, "file:"+cf.Path)
			}
		}
		if len(reasons) > 0 {
			matched = append(matched, sc)
			matchedByMap[sc.File] = reasons
		}
	}

	reportAbs := filepath.Join(projectRoot, filepath.FromSlash(defaultReviewPacketReportPath))
	data, err := os.ReadFile(reportAbs)
	var report *rehearseLatestReport
	var staleness []string
	var unapprovedAI []string

	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			staleness = append(staleness, "missing_report (.specscore/rehearse/latest.json not found)")
		} else {
			summary.OverallStatus = "inconclusive"
			staleness = append(staleness, fmt.Sprintf("unreadable_report (%v)", err))
		}
	} else {
		summary.ReportPath = defaultReviewPacketReportPath
		var rep rehearseLatestReport
		if uerr := json.Unmarshal(data, &rep); uerr != nil {
			summary.OverallStatus = "inconclusive"
			staleness = append(staleness, fmt.Sprintf("invalid_report_json (%v)", uerr))
		} else {
			report = &rep
			summary.ReportGitSHA = rep.GitSHA
			summary.ReportGitDirty = rep.GitDirty
			summary.ReportStartedAt = rep.StartedAt

			if rep.GitDirty {
				staleness = append(staleness, "recorded_from_dirty_worktree (git_dirty=true)")
			}
			if worktreeDirty {
				staleness = append(staleness, "worktree_dirty (current working tree has uncommitted edits)")
			}
			if rep.GitSHA == "" {
				staleness = append(staleness, "missing_report_git_sha")
			} else if currentHEAD == "" {
				staleness = append(staleness, "unknown_current_head")
			} else if rep.GitSHA != currentHEAD {
				staleness = append(staleness, fmt.Sprintf("head_advanced (report=%s current=%s)", shortSHA(rep.GitSHA), shortSHA(currentHEAD)))
			}
			if headSHA != "" && currentHEAD != "" && headSHA != currentHEAD {
				staleness = append(staleness, fmt.Sprintf("head_ref_not_current_head (target=%s current=%s)", shortSHA(headSHA), shortSHA(currentHEAD)))
			}
			if isUnapprovedEvidenceLegacy(rep.EvidenceClass, rep.EvidenceAuthority) {
				msg := fmt.Sprintf("Rehearsal report %s uses unapproved evidence (class=%q authority=%q)", defaultReviewPacketReportPath, rep.EvidenceClass, rep.EvidenceAuthority)
				unapprovedAI = append(unapprovedAI, msg)
				staleness = append(staleness, "unapproved_ai_inferred_evidence")
			}
		}
	}

	reportByFile := map[string]rehearseScenarioReport{}
	if report != nil {
		for _, sr := range report.Scenarios {
			reportByFile[filepath.ToSlash(sr.File)] = sr
		}
	}

	isReportStale := len(staleness) > 0
	anyFail := false
	anyMissingScenario := false
	anyUnapprovedScenario := false

	for _, sc := range matched {
		item := RehearseScenarioStatus{
			File:      sc.File,
			Verifies:  sc.Verifies,
			MatchedBy: matchedByMap[sc.File],
		}
		if sr, ok := reportByFile[sc.File]; ok {
			item.ReportedStatus = sr.Status
			item.EvidenceClass = sr.EvidenceClass
			item.EvidenceAuthority = sr.EvidenceAuthority
			if len(item.Verifies) == 0 && len(sr.Verifies) > 0 {
				item.Verifies = sr.Verifies
			}
			if isUnapprovedEvidenceLegacy(sr.EvidenceClass, sr.EvidenceAuthority) {
				anyUnapprovedScenario = true
				item.Stale = true
				item.EffectiveStatus = "inconclusive (unapproved_ai_evidence)"
				unapprovedAI = appendUniqueString(unapprovedAI, fmt.Sprintf("Rehearsal scenario %s uses unapproved evidence (class=%q authority=%q)", sc.File, sr.EvidenceClass, sr.EvidenceAuthority))
			} else if isReportStale {
				item.Stale = true
				item.EffectiveStatus = sr.Status + " (stale)"
			} else {
				item.EffectiveStatus = sr.Status
				if sr.Status == "fail" {
					anyFail = true
				} else if sr.Status != "pass" {
					anyMissingScenario = true
				}
			}
		} else {
			anyMissingScenario = true
			item.ReportedStatus = "missing"
			item.EffectiveStatus = "unrun"
			item.Stale = isReportStale
		}
		summary.MatchedScenarios = append(summary.MatchedScenarios, item)
	}

	switch {
	case report == nil:
		if summary.OverallStatus != "inconclusive" {
			summary.OverallStatus = "missing"
		}
	case anyFail:
		summary.OverallStatus = "failing"
	case isReportStale:
		// Distinguish dirty/advanced SHA staleness vs unapproved/missing SHA inconclusiveness.
		if slices.Contains(staleness, "missing_report_git_sha") || slices.Contains(staleness, "unknown_current_head") || slices.Contains(staleness, "unapproved_ai_inferred_evidence") {
			summary.OverallStatus = "inconclusive"
		} else {
			summary.OverallStatus = "stale"
		}
	case anyUnapprovedScenario:
		summary.OverallStatus = "inconclusive"
	case len(matched) == 0:
		staleness = append(staleness, "no_matched_rehearse_scenarios")
		summary.OverallStatus = "missing"
	case anyMissingScenario:
		staleness = append(staleness, "matched_scenario_not_verified_pass")
		summary.OverallStatus = "inconclusive"
	default:
		summary.OverallStatus = "fresh"
	}

	summary.StalenessReasons = staleness
	return summary, unapprovedAI
}

func isUnapprovedEvidenceLegacy(evidenceClass, evidenceAuthority string) bool {
	if evidenceClass == "ai_inferred" {
		return true
	}
	return evidenceAuthority == "discovered_candidate" || evidenceAuthority == "proposed_unapproved"
}

func reviewPacketCacheKeyLegacy(baseSHA, headSHA string, dirty bool, fedFP string, depth int, target string) string {
	dirtyTag := "clean"
	if dirty {
		dirtyTag = "dirty"
	}
	if fedFP == "" {
		fedFP = "none"
	}
	return fmt.Sprintf("review-packet:v2:%s:%s:%s:%s:%d:%s", baseSHA, headSHA, dirtyTag, fedFP, depth, strings.TrimSpace(target))
}
