package themes

import (
	"bytes"
	"encoding/json"

	"moodle-theme-shop-backend/internal/themecontract"
)

type Theme struct {
	ThemeSummary
	PublicRevision string          `json:"publicationRevision,omitempty"`
	Rules          json.RawMessage `json:"rules"`
}

type ThemeSummary struct {
	Id          string `json:"id"`
	Name        string `json:"name"`
	Site        string `json:"site"`
	Author      string `json:"author"`
	Description string `json:"description"`
	Version     string `json:"version"`
}

// EncodePortable validates the same representation served as an attachment.
func EncodePortable(theme Theme) ([]byte, error) {
	// Explicit projection prevents database/API fields from entering portable files.
	portable := struct {
		Name        string          `json:"name"`
		Site        string          `json:"site"`
		Author      string          `json:"author"`
		Description string          `json:"description"`
		Version     string          `json:"version"`
		Rules       json.RawMessage `json:"rules"`
	}{theme.Name, theme.Site, theme.Author, theme.Description, theme.Version, theme.Rules}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(portable); err != nil {
		return nil, err
	}
	data := bytes.TrimSuffix(buffer.Bytes(), []byte{'\n'})
	return data, themecontract.ValidatePortable(data)
}
