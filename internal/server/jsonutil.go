package server

import (
	"bytes"
	"encoding/json"
	"net/http"
)

// jsonMarshalIndent / jsonUnmarshal 是 students.go 用到的小封装，
// 集中在此避免到处 import encoding/json。
func jsonMarshalIndent(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func jsonUnmarshal(data []byte, v any) error {
	return json.Unmarshal(data, v)
}

// decodeJSONBody 解析请求体为 JSON 结构，统一返回解析错误。
func decodeJSONBody(r *http.Request, v any) error {
	return json.NewDecoder(r.Body).Decode(v)
}
