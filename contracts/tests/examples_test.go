package tests

import (
	"bytes"
	"encoding/json"
	"errors"
	"path"
	"reflect"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/contracts"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/core"
	"github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/engine"
)

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := contracts.Files.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func list(t *testing.T, dir string) (out []string) {
	t.Helper()
	ents, err := contracts.Files.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() != "expect.json" {
			out = append(out, e.Name())
		}
	}
	return
}

// accept 는 제품이 쓰는 바로 그 길로 읽는다.
func accept(data []byte) error {
	var head struct{ Format string }
	_ = json.Unmarshal(data, &head)
	switch strings.SplitN(head.Format, "/", 2)[0] {
	case "drc-target":
		_, err := core.ParseTarget(data)
		return err
	case "drc-run":
		return core.Strict(data, core.FormatRun, &core.Run{})
	case "drc-drill":
		return core.Strict(data, core.FormatDrill, &core.Drill{})
	case "drc-check":
		return core.Strict(data, core.FormatCheck, &core.Check{})
	}
	if v, ok := contracts.Types[head.Format]; ok {
		return core.Strict(data, head.Format, reflect.New(reflect.TypeOf(v)).Interface())
	}
	return core.ErrBadData
}

func compile(t *testing.T, data []byte) *jsonschema.Schema {
	t.Helper()
	var head struct{ Format string }
	_ = json.Unmarshal(data, &head)
	file := "schema/" + strings.ReplaceAll(head.Format, "/", "-") + ".json"
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(read(t, file)))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(file, doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile(file)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// C11: 좋은 예는 읽히고 나쁜 예는 정해진 까닭으로 거절된다. JSON Schema와 Go가 같은 답을 내는지도 본다.
func TestC11Examples(t *testing.T) {
	seen := map[string]bool{}
	for _, name := range list(t, "examples/good") {
		data := read(t, path.Join("examples/good", name))
		if err := accept(data); err != nil {
			t.Errorf("좋은 예 %s를 거절했다: %v", name, err)
		}
		inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if err := compile(t, data).Validate(inst); err != nil {
			t.Errorf("좋은 예 %s가 자료 모양과 다르다: %v", name, err)
		}
		var head struct{ Format string }
		_ = json.Unmarshal(data, &head)
		seen[head.Format] = true
	}
	for f := range contracts.Types {
		if !seen[f] {
			t.Errorf("%s의 좋은 예가 없다", f)
		}
	}
	var expect map[string]string
	if err := json.Unmarshal(read(t, "examples/bad/expect.json"), &expect); err != nil {
		t.Fatal(err)
	}
	for _, name := range list(t, "examples/bad") {
		err := accept(read(t, path.Join("examples/bad", name)))
		got := "accepted"
		if errors.Is(err, core.ErrTooNew) {
			got = "too_new"
		} else if errors.Is(err, core.ErrBadData) {
			got = "bad_data"
		}
		if got != expect[name] {
			t.Errorf("나쁜 예 %s: %s이어야 하는데 %s (%v)", name, expect[name], got, err)
		}
	}
}

func TestErrorNames(t *testing.T) {
	var file map[string]struct{ Code string }
	if err := json.Unmarshal(read(t, "errors.json"), &file); err != nil {
		t.Fatal(err)
	}
	have := map[string]error{"ErrPartial": engine.ErrPartial, "ErrWrongPassword": engine.ErrWrongPassword, "ErrDenied": engine.ErrDenied, "ErrUnreachable": engine.ErrUnreachable,
		"ErrFull": engine.ErrFull, "ErrCorrupt": engine.ErrCorrupt, "ErrConflict": engine.ErrConflict, "ErrRepoExists": engine.ErrRepoExists, "ErrNoRepo": engine.ErrNoRepo,
		"ErrTooNew": engine.ErrTooNew, "ErrEngineChanged": engine.ErrEngineChanged, "ErrNotEmpty": engine.ErrNotEmpty, "ErrUnknown": engine.ErrUnknown}
	if len(have) != len(file) {
		t.Errorf("오류의 수가 다르다: 파일 %d, 코드 %d", len(file), len(have))
	}
	for name, e := range have {
		if file[name].Code != engine.Code(e) {
			t.Errorf("%s: 파일 %q, 코드 %q", name, file[name].Code, engine.Code(e))
		}
	}
}
