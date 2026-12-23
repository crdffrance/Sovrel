package engine

import (
	"encoding/json"
	"strconv"

	"sovrel.local/sovrel/internal/model"
)

// Match the existing manifest byte for byte. Mixed pages still benefit
// when most entries are small, regular files. Delegate all escaping,
// attributes, links and non-standard fields to encoding/json.
func encodePage(entries []model.Entry) ([]byte, error) {
	if len(entries) < 128 {
		return json.Marshal(entries)
	}
	buf := make([]byte, 0, len(entries)*256+2)
	buf = append(buf, '[')
	for i := range entries {
		if i != 0 {
			buf = append(buf, ',')
		}
		e := &entries[i]
		if e.Kind != "file" || len(e.PackRefs) != 1 || len(e.Chunks) != 1 || e.Size <= 0 || len(e.Attributes) != 0 || e.Target != "" || !validID(e.Chunks[0]) || !plainName(e.Path) {
			data, err := json.Marshal(e)
			if err != nil {
				return nil, err
			}
			buf = append(buf, data...)
			continue
		}
		buf = append(buf, `{"pack_refs":[`...)
		buf = strconv.AppendUint(buf, uint64(e.PackRefs[0]), 10)
		buf = append(buf, `],"path":"`...)
		buf = append(buf, e.Path...)
		buf = append(buf, `","kind":"file","mode":`...)
		buf = strconv.AppendUint(buf, uint64(e.Mode), 10)
		buf = append(buf, `,"uid":`...)
		buf = strconv.AppendInt(buf, int64(e.UID), 10)
		buf = append(buf, `,"gid":`...)
		buf = strconv.AppendInt(buf, int64(e.GID), 10)
		buf = append(buf, `,"mtime":"`...)
		var err error
		buf, err = e.Mtime.AppendText(buf)
		if err != nil {
			return nil, err
		}
		buf = append(buf, `","size":`...)
		buf = strconv.AppendInt(buf, e.Size, 10)
		buf = append(buf, `,"chunks":["`...)
		buf = append(buf, e.Chunks[0]...)
		buf = append(buf, `"]}`...)
	}
	return append(buf, ']'), nil
}

func plainName(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < ' ' || c >= 0x80 || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			return false
		}
	}
	return true
}
