package profilefuncs

import (
	"encoding/json"
	"github.com/bluesky-social/indigo/api/agnostic"
)

func CheckTags(text *agnostic.RepoGetRecord_Output) bool {
	var data map[string]any
	jsn, _ := json.Marshal(text.Value)

	var res bool

	_ = json.Unmarshal(jsn, &data)

	tag1 := data["tag_main"].(string)
	tag2 := data["tag_hobby"].(string)
	tag3 := data["tag_fandom1"].(string)
	tag4 := data["tag_fandom2"].(string)
	tag5 := data["tag_minor_activity"].(string)

	switch {
	case tag1 == "":
		res = true
	case tag2 == "":
		res = true
	case tag3 == "":
		res = true
	case tag4 == "":
		res = true
	case tag5 == "":
		res = true
	default:
		res = false
	}

	/* parts := strings.Split(text, `"description":`)
	if len(parts) < 2 {
		return ""
	}

	desc := strings.Split(parts[1], "}")
	if len(desc) < 1 {
		return ""
	}

	return desc[0] */

	return res
}
