// 자료 모양(JSON Schema)을 Go의 형에서 만든다. 손으로 두 번 적으면 어긋나기 때문이다.
//
//	go run ./tools/contracts          contracts/schema 를 새로 쓴다
//	go run ./tools/contracts -check   다르면 실패한다
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/contracts"
)

func schema(t reflect.Type) map[string]any {
	switch {
	case t == reflect.TypeFor[time.Time]():
		return map[string]any{"type": "string", "format": "date-time"}
	case t.Kind() == reflect.Pointer:
		return schema(t.Elem())
	}
	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int64:
		return map[string]any{"type": "integer"}
	case reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Slice:
		return map[string]any{"type": []string{"array", "null"}, "items": schema(t.Elem())}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": schema(t.Elem())}
	case reflect.Struct:
		props, need := map[string]any{}, []string{}
		for i := range t.NumField() {
			f := t.Field(i)
			name, opt, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "" || name == "-" {
				continue
			}
			s := schema(f.Type)
			if e := f.Tag.Get("enum"); e != "" {
				s["enum"] = strings.Split(e, ",")
			}
			props[name] = s
			if !strings.Contains(opt, "omit") {
				need = append(need, name)
			}
		}
		return map[string]any{"type": "object", "properties": props, "required": need, "additionalProperties": false}
	}
	panic("모르는 형: " + t.String())
}

func main() {
	check := flag.Bool("check", false, "다르면 실패한다")
	flag.Parse()
	bad := false
	for format, v := range contracts.Types {
		s := schema(reflect.TypeOf(v))
		s["$schema"], s["title"] = "https://json-schema.org/draft/2020-12/schema", format
		s["properties"].(map[string]any)["format"] = map[string]any{"const": format}
		out, _ := json.MarshalIndent(s, "", " ")
		out = append(out, '\n')
		p := filepath.Join("contracts", "schema", strings.ReplaceAll(format, "/", "-")+".json")
		if *check {
			have, _ := os.ReadFile(p)
			if !bytes.Equal(have, out) {
				fmt.Fprintln(os.Stderr, "어긋남:", p, "- go run ./tools/contracts 를 돌린다")
				bad = true
			}
		} else if err := os.WriteFile(p, out, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			bad = true
		}
	}
	if bad {
		os.Exit(1)
	}
}
