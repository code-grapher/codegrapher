package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/specscore/codegrapher/federation"
	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/intelligence"
	json "github.com/specscore/codegrapher/internal/jsoncompat"
	"github.com/specscore/codegrapher/store"
)

func (h *toolHandlers) showIntelligenceTools() bool {
	if h.intelToolsVisible != nil {
		return *h.intelToolsVisible
	}
	raw := strings.TrimSpace(os.Getenv("CODEGRAPH_MCP_INTELLIGENCE"))
	return raw != "" && raw != "0" && strings.ToLower(raw) != "false"
}

func (h *toolHandlers) withIntelligenceCompiler(args map[string]any, fn func(*intelligence.Compiler) (any, error)) toolResult {
	fedReg, ferr := federation.NewRegistryFromAny(args["repos"], os.Getenv(federation.EnvRepos))
	if ferr != nil {
		return errorResult(fmt.Sprintf("Invalid repos federation mapping: %s", ferr))
	}

	var rawProjectPath string
	if v, ok := args["projectPath"].(string); ok {
		rawProjectPath = strings.TrimSpace(v)
	}

	root := h.backend.GetProjectRoot()
	if rawProjectPath != "" {
		absTarget, err := filepath.Abs(rawProjectPath)
		if err != nil {
			return errorResult(fmt.Sprintf("Invalid projectPath %q: %s", rawProjectPath, err))
		}
		absRoot := ""
		if root != "" {
			if r, rerr := filepath.Abs(root); rerr == nil {
				absRoot = r
			}
		}
		if absRoot == "" || absTarget != absRoot {
			if !indexer.IsInitialized(absTarget) {
				return errorResult(fmt.Sprintf("CodeGraph not initialized in %s; run 'codegrapher init' there first", absTarget))
			}
			idx, err := indexer.OpenReadOnly(absTarget, indexer.Options{})
			if err != nil {
				return errorResult(fmt.Sprintf("Failed to open index in %s: %s", absTarget, err))
			}
			defer func() { _ = idx.Close() }()
			check := idx.StartRead()

			var cache intelligence.Cache
			if fc, ferr := intelligence.NewFileCache(filepath.Join(absTarget, ".codegraph", "intelligence-cache")); ferr == nil {
				cache = fc
			} else {
				cache = intelligence.NewMemoryCache()
			}
			cache = wrapMCPCCICache(absTarget, cache)
			comp := intelligence.NewMultiStoreCompiler(
				idx.Stores(),
				intelligence.WithProjectRoot(absTarget),
				intelligence.WithCache(cache),
				intelligence.WithFederationRegistry(fedReg),
				intelligence.WithCacheable(func() bool { return check.Warning() == nil }),
			)
			result := marshalIntelligenceResult(fn(comp))
			result.warn(check.Warning())
			result.checked = true
			return result
		}
	}

	ib, ok := h.backend.(IntelligenceBackend)
	if !ok {
		return errorResult("Intelligence tools require a store-backed GraphBackend")
	}
	stores := ib.IntelligenceStores()
	if len(stores) == 0 {
		return errorResult("No graph stores available for intelligence compilation")
	}
	cache := h.ensureMCPIntelCache(root)
	check := indexer.StartRead(root, stores)
	comp := intelligence.NewMultiStoreCompiler(
		stores,
		intelligence.WithProjectRoot(root),
		intelligence.WithCache(cache),
		intelligence.WithFederationRegistry(fedReg),
		intelligence.WithCacheable(func() bool { return check.Warning() == nil }),
	)
	return marshalIntelligenceResult(fn(comp))
}

func (h *toolHandlers) ensureMCPIntelCache(projectRoot string) intelligence.Cache {
	h.intelCacheMu.Lock()
	defer h.intelCacheMu.Unlock()
	if h.intelCache == nil {
		h.intelCache = intelligence.NewMemoryCache()
	}
	h.intelCache = wrapMCPCCICache(projectRoot, h.intelCache)
	return h.intelCache
}

func wrapMCPCCICache(projectRoot string, base intelligence.Cache) intelligence.Cache {
	if cciDisabledByEnv() {
		return base
	}
	if _, ok := base.(*intelligence.CCICache); ok {
		return base
	}
	cciCache, err := intelligence.NewCCICache(intelligence.CCICacheConfig{
		ProjectRoot:   projectRoot,
		LocalFallback: base,
	})
	if err != nil {
		return base
	}
	return cciCache
}

func cciDisabledByEnv() bool {
	raw := strings.TrimSpace(os.Getenv("CODEGRAPH_NO_CCI"))
	return raw != "" && raw != "0" && strings.ToLower(raw) != "false"
}

func marshalIntelligenceResult(val any, err error) toolResult {
	if err != nil {
		return errorResult(store.AsCorrupt(err).Error())
	}
	data, merr := json.MarshalIndent(val)
	if merr != nil {
		return errorResult(fmt.Sprintf("Failed to encode intelligence result: %s", merr))
	}
	return textResultOf(string(data))
}

func (h *toolHandlers) handleSymbolBrief(args map[string]any) toolResult {
	symbol, errRes := h.validateString(args["symbol"], "symbol")
	if errRes != nil {
		return *errRes
	}
	return h.withIntelligenceCompiler(args, func(c *intelligence.Compiler) (any, error) {
		return c.GetSymbolBrief(symbol)
	})
}

func (h *toolHandlers) handleComponentBrief(args map[string]any) toolResult {
	path, errRes := h.validateString(args["path"], "path")
	if errRes != nil {
		return *errRes
	}
	return h.withIntelligenceCompiler(args, func(c *intelligence.Compiler) (any, error) {
		return c.GetComponentBrief(path)
	})
}

func (h *toolHandlers) handleArchitectureBrief(args map[string]any) toolResult {
	return h.withIntelligenceCompiler(args, func(c *intelligence.Compiler) (any, error) {
		return c.GetArchitectureBrief()
	})
}

func (h *toolHandlers) handleChangeImpact(args map[string]any) toolResult {
	target, errRes := h.validateString(args["target"], "target")
	if errRes != nil {
		return *errRes
	}
	depth := intArg(args, "depth", 2)
	if depth <= 0 {
		depth = 2
	}
	return h.withIntelligenceCompiler(args, func(c *intelligence.Compiler) (any, error) {
		return c.GetChangeImpact(target, depth)
	})
}

func (h *toolHandlers) handleTaskContext(args map[string]any) toolResult {
	queryStr, errRes := h.validateString(args["query"], "query")
	if errRes != nil {
		return *errRes
	}
	budget := intArg(args, "budgetTokens", 2000)
	if budget <= 0 {
		budget = 2000
	}
	return h.withIntelligenceCompiler(args, func(c *intelligence.Compiler) (any, error) {
		return c.GetTaskContext(queryStr, budget)
	})
}

func (h *toolHandlers) handleExpandContext(args map[string]any) toolResult {
	nodeID, errRes := h.validateString(args["nodeId"], "nodeId")
	if errRes != nil {
		return *errRes
	}
	return h.withIntelligenceCompiler(args, func(c *intelligence.Compiler) (any, error) {
		return c.ExpandContextNode(nodeID)
	})
}

func (h *toolHandlers) handleReviewPacket(args map[string]any) toolResult {
	baseRef := "HEAD~1"
	if args["baseRef"] != nil {
		v, errRes := h.validateString(args["baseRef"], "baseRef")
		if errRes != nil {
			return *errRes
		}
		baseRef = v
	}
	headRef := "HEAD"
	if args["headRef"] != nil {
		v, errRes := h.validateString(args["headRef"], "headRef")
		if errRes != nil {
			return *errRes
		}
		headRef = v
	}
	var target string
	if args["target"] != nil {
		v, errRes := h.validateString(args["target"], "target")
		if errRes != nil {
			return *errRes
		}
		target = v
	}
	depth := intArg(args, "depth", 2)
	if depth <= 0 {
		depth = 2
	}
	return h.withIntelligenceCompiler(args, func(c *intelligence.Compiler) (any, error) {
		return c.GetReviewPacket(baseRef, headRef, intelligence.ReviewPacketOptions{
			Target: target,
			Depth:  depth,
		})
	})
}
