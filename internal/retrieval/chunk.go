package retrieval

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

// Chunking. Long descriptions and long column lists are split into
// overlapping windows.
const (
	descriptionWindow  = 60 // words
	descriptionOverlap = 15
	columnWindow       = 16 // column names
	columnOverlap      = 4
)

type chunkKind int

const (
	chunkResource chunkKind = iota
	chunkColumn
	chunkValue
)

// chunk is one searchable piece of the current effective schema or
// vocabulary. text is what gets embedded and sha identifies it: a stored
// vector is only ever used for a chunk whose text is byte-identical.
type chunk struct {
	kind     chunkKind
	resource string
	column   string       // column and value chunks
	entry    *vocab.Entry // value chunks
	text     string
	sha      string
	// columnList: text lists columns of the resource.
	columnList bool

	// Lexical fields.
	names   string   // the object's own name (or the value)
	aliases []string // synonyms, vocabulary aliases
	context string   // names of the enclosing resource and column
	body    string   // description, column list
}

// buildChunks renders eff and the resolved vocabulary into chunks in a
// deterministic order. eff is the authorization boundary: hidden objects
// are already gone, and the tenant column is skipped here.
func buildChunks(eff *schema.Effective, entries []vocab.Entry, tenantColumn *string) []chunk {
	var out []chunk
	add := func(c chunk) {
		sum := sha256.Sum256([]byte(c.text))
		c.sha = hex.EncodeToString(sum[:])
		out = append(out, c)
	}
	for i := range eff.Resources {
		r := &eff.Resources[i]
		head := r.ID + " (" + strings.ReplaceAll(string(r.Kind), "_", " ") + ")" + also(r.Synonyms)
		for j, d := range windowsOrEmpty(r.Description) {
			c := chunk{kind: chunkResource, resource: r.ID, text: sentence(head, d), body: d}
			if j == 0 { // names count once, not once per window
				c.names, c.aliases = r.Name, r.Synonyms
			}
			c.context = r.Schema
			add(c)
		}
		var names []string
		for j := range r.Columns {
			c := &r.Columns[j]
			if tenantColumn != nil && c.Name == *tenantColumn {
				continue
			}
			names = append(names, strings.Join(words(c.Name), "_")) // one word per column, for windowing
			head := r.ID + "." + c.Name + " (" + string(c.Category) + " column)" + also(c.Synonyms)
			for k, d := range windowsOrEmpty(c.Description) {
				cc := chunk{kind: chunkColumn, resource: r.ID, column: c.Name, text: sentence(head, d), body: d, context: r.Name}
				if k == 0 {
					cc.names, cc.aliases = c.Name, c.Synonyms
				}
				add(cc)
			}
		}
		for _, w := range windows(strings.Join(names, " "), columnWindow, columnOverlap) {
			add(chunk{kind: chunkResource, resource: r.ID, text: r.ID + " columns: " + w, body: w, context: r.Name, columnList: true})
		}
	}
	for i := range entries {
		e := &entries[i]
		add(chunk{kind: chunkValue, resource: e.Resource, column: e.Column, entry: e,
			text:  sentence(e.Value+" (value of "+e.Resource+"."+e.Column+")"+also(e.Aliases), e.Description),
			names: e.Value, aliases: e.Aliases, body: e.Description, context: lastPart(e.Resource) + " " + e.Column})
	}
	return out
}

func windowsOrEmpty(d string) []string {
	if w := windows(d, descriptionWindow, descriptionOverlap); w != nil {
		return w
	}
	return []string{""}
}

func also(synonyms []string) string {
	if len(synonyms) == 0 {
		return ""
	}
	return ", also called " + strings.Join(synonyms, ", ")
}

func sentence(head, body string) string {
	if body == "" {
		return head
	}
	return head + ": " + body
}

func lastPart(id string) string { return id[strings.LastIndexByte(id, '.')+1:] }

// distinctSHAs returns the content hashes of chunks without repeats.
func distinctSHAs(chunks []chunk) []string {
	seen := make(map[string]bool, len(chunks))
	out := make([]string, 0, len(chunks))
	for i := range chunks {
		if !seen[chunks[i].sha] {
			seen[chunks[i].sha] = true
			out = append(out, chunks[i].sha)
		}
	}
	return out
}
