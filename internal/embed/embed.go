// Package embed is the semantic-recall backend (proposal "Planned: semantic
// recall"): embeddings from an OpenAI-compatible /embeddings endpoint —
// typically the lab's LiteLLM proxy — stored as float32 blobs in the same
// per-project SQLite. Like every LLM touchpoint in aimem it is optional and
// fail-open: no key configured means BM25-only recall, and an embedding
// failure at query time silently degrades to BM25.
package embed

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"aimem/internal/llmrate"
	"aimem/internal/provider"
)

// Client calls an OpenAI-compatible embeddings endpoint.
type Client struct {
	BaseURL string
	APIKey  string
	Model   string
	// Dim truncates the embedding (OpenAI "dimensions"; honoured by
	// text-embedding-3-* and Google's compat endpoint). 0 = provider
	// default. A 3072-dim vector is 12KB, and recall, curation dedup and
	// the nightly sweep all scan every vector, so this is the cheapest
	// lever on a knowledge base heading past ~10^3 facts/project.
	Dim int
}

// Key identifies the vector space these embeddings live in. Vectors of
// different dimensions are not comparable (Cosine returns 0), so the
// dimension is part of the identity: changing it makes NeedingEmbedding
// see every fact as unembedded and re-embed it, instead of silently
// mixing two incompatible spaces under one name.
func (c *Client) Key() string {
	if c == nil {
		return ""
	}
	if c.Dim > 0 {
		return fmt.Sprintf("%s@%d", c.Model, c.Dim)
	}
	return c.Model
}

// ForRoot returns a configured client, or nil when embedding is not
// enabled on this machine. Opt-in is AIMEM_EMBED_MODEL plus a resolvable
// endpoint — the model's providers.json binding, or the legacy
// AIMEM_OPENAI_API_KEY env pair. Machines that must not egress simply
// configure neither.
func ForRoot(root string) *Client {
	return ForModel(root, os.Getenv("AIMEM_EMBED_MODEL"))
}

// Why says, in operator terms, why ForRoot would return nil: the model
// is unset, or its endpoint cannot serve (provider.Lookup's reason).
// "" when embeddings are on.
func Why(root string) string {
	return WhyModel(root, os.Getenv("AIMEM_EMBED_MODEL"))
}

// WhyModel is Why for a named model instead of the environment's.
func WhyModel(root, model string) string {
	if model == "" {
		return "AIMEM_EMBED_MODEL is unset"
	}
	return provider.Explain(root, model, "openai")
}

// ForModel resolves model through the provider registry (its binding,
// or the env pair for an unbound name) into a client; nil when no
// OpenAI-compatible endpoint serves it — Why has the reason.
func ForModel(root, model string) *Client {
	dim, _ := strconv.Atoi(os.Getenv("AIMEM_EMBED_DIM"))
	return ForModelDim(root, model, dim)
}

// ForModelDim is ForModel with the dimension setting given rather than
// read from this process's environment: for a key another process (the
// hub's timer, under the env file) resolves.
func ForModelDim(root, model string, dim int) *Client {
	if model == "" {
		return nil
	}
	ep, why := provider.Lookup(root, model, "openai")
	if why != "" {
		return nil
	}
	// ep.Model is the payload name (an alias binding's upstream); vectors
	// are keyed by it too, consistently on the write and query paths.
	return &Client{BaseURL: ep.BaseURL, APIKey: ep.Token, Model: ep.Model, Dim: dim}
}

// Embed returns one vector per input text, in order, plus the request's
// token usage (for spend metering). Calls are PACED process-wide and
// transient upstream blocks retry with backoff (llmrate) — a curation
// sweep must trickle, not burst, or Cloudflare-fronted provider chains
// block the whole batch (2026-09-04 incident).
func (c *Client) Embed(texts []string) ([][]float32, int64, error) {
	payload := map[string]any{"model": c.Model, "input": texts}
	if c.Dim > 0 {
		payload["dimensions"] = c.Dim
	}
	body, _ := json.Marshal(payload)
	var out struct {
		Data []struct {
			Index int `json:"index"`
			// Pointers, because the decoder reads a null among plain numbers as 0.
			Embedding []*float32 `json:"embedding"`
		} `json:"data"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Usage struct {
			PromptTokens int64 `json:"prompt_tokens"`
			TotalTokens  int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	var status int
	var tokens int64
	for attempt := 0; ; attempt++ {
		llmrate.Wait()
		req, err := http.NewRequest("POST", strings.TrimRight(c.BaseURL, "/")+"/embeddings", bytes.NewReader(body))
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
		resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
		if err != nil {
			return nil, 0, err
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		status = resp.StatusCode
		out.Data, out.Error = nil, nil
		jsonErr := json.Unmarshal(raw, &out)
		if r := llmrate.Refused(status, raw); r != nil {
			llmrate.Refuse(llmrate.CallEmbeddings, r)
			return nil, 0, r
		}
		reason := ""
		if llmrate.Blocked(status, string(raw), jsonErr == nil) {
			reason = fmt.Sprintf("embeddings HTTP %d", status)
		} else if out.Error != nil && llmrate.BlockedMessage(out.Error.Message) {
			reason = "embeddings proxy error: " + llmrate.Clip(out.Error.Message, 120)
		}
		if reason != "" {
			llmrate.Penalize(reason)
			if attempt < llmrate.Retries() {
				d := llmrate.RetryDelay(attempt)
				fmt.Fprintf(os.Stderr, "aimem llmrate: retrying embeddings in %s (attempt %d/%d)\n",
					d.Round(time.Second), attempt+1, llmrate.Retries())
				llmrate.SleepRetry(d)
				continue
			}
			return nil, 0, llmrate.Answered(status, "embeddings blocked upstream after %d attempts (HTTP %d): %s",
				attempt+1, status, llmrate.Clip(string(raw), 200))
		}
		if jsonErr == nil {
			llmrate.Recover()
		}
		if tokens = out.Usage.TotalTokens; tokens == 0 {
			tokens = out.Usage.PromptTokens
		}
		if err := llmrate.ErrorAnswer("embeddings", status, raw); err != nil {
			return nil, tokens, err
		}
		if jsonErr != nil {
			return nil, 0, fmt.Errorf("bad embeddings response (HTTP %d): %s", status, llmrate.Clip(string(raw), 200))
		}
		break
	}
	if len(out.Data) != len(texts) {
		return nil, tokens, fmt.Errorf("embeddings returned %d vectors for %d inputs", len(out.Data), len(texts))
	}
	vecs := make([][]float32, len(texts))
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(vecs) {
			return nil, tokens, fmt.Errorf("embeddings returned out-of-range index %d", d.Index)
		}
		// A provider that ignores "dimensions" would hand back full-width
		// vectors that then get stored under the truncated key — two
		// incompatible spaces under one name. Refuse instead.
		if c.Dim > 0 && len(d.Embedding) != c.Dim {
			return nil, tokens, fmt.Errorf("provider ignored dimensions=%d and returned %d (model %q)",
				c.Dim, len(d.Embedding), c.Model)
		}
		vec := make([]float32, len(d.Embedding))
		for i, n := range d.Embedding {
			if n == nil {
				return nil, tokens, fmt.Errorf("embeddings returned null as number %d of input %d", i+1, d.Index+1)
			}
			vec[i] = *n
		}
		vecs[d.Index] = vec
	}
	// An item can lack its vector, or two items name the same input.
	for i, v := range vecs {
		if len(v) == 0 {
			return nil, tokens, fmt.Errorf("embeddings returned no vector for input %d of %d", i+1, len(vecs))
		}
	}
	llmrate.Succeeded(llmrate.CallEmbeddings)
	return vecs, tokens, nil
}

// Encode packs a vector as little-endian float32 for BLOB storage.
func Encode(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return b
}

// Decode unpacks an Encode blob.
func Decode(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v
}

// Cosine similarity; 0 on dimension mismatch or zero vectors, so a stray
// model change can never rank anything.
func Cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
