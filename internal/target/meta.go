package target

import (
	"encoding/json"
	"slices"
)

// metaFailure is an error of Meta, the same on Threads and on Facebook.
type metaFailure struct {
	Error struct {
		Message   string `json:"message"`
		Detail    string `json:"error_user_msg"`
		Code      int    `json:"code"`
		Transient bool   `json:"is_transient"`
	} `json:"error"`
}

func metaError(b []byte) string {
	var f metaFailure
	json.Unmarshal(b, &f)
	if f.Error.Detail != "" {
		return f.Error.Detail
	}
	return f.Error.Message
}

// metaAgain finds the failures that pass with time, because Meta answers 400 to them too.
func metaAgain(b []byte) (limited, transient bool) {
	var f metaFailure
	json.Unmarshal(b, &f)
	return slices.Contains([]int{4, 17, 32, 341, 613}, f.Error.Code), f.Error.Transient
}
