package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// ErrTooNew 는 이 프로그램이 모르는 판이다. 짐작해서 읽지 않는다.
var (
	ErrTooNew  = errors.New("더 새 노아가 필요합니다")
	ErrBadData = errors.New("자료의 모양이 약속과 다릅니다")
)

// Strict 는 아는 칸만 있는 JSON 하나를 읽고, 정해진 낱말만 받는다. 뒤에 다른 것이 붙어 있어도 거절한다.
func Strict(data []byte, format string, into any) error {
	var head struct {
		Format string `json:"format"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return fmt.Errorf("%w: JSON이 아닙니다", ErrBadData)
	}
	if head.Format != format {
		name, ver, _ := strings.Cut(head.Format, "/")
		want, have, _ := strings.Cut(format, "/")
		if name == want && ver != have && ver != "" {
			return fmt.Errorf("%w: %.40q", ErrTooNew, head.Format)
		}
		return fmt.Errorf("%w: 형식이 %.40q입니다", ErrBadData, head.Format)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("%w: %.200v", ErrBadData, err)
	}
	if dec.More() {
		return fmt.Errorf("%w: 뒤에 다른 것이 붙어 있습니다", ErrBadData)
	}
	if bad := enums(reflect.ValueOf(into)); bad != "" {
		return fmt.Errorf("%w: %s", ErrBadData, bad)
	}
	return nil
}

// enums 는 enum 표시가 있는 칸에 정해진 낱말만 있는지 본다.
func enums(v reflect.Value) string {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			return enums(v.Elem())
		}
	case reflect.Slice:
		for i := range v.Len() {
			if s := enums(v.Index(i)); s != "" {
				return s
			}
		}
	case reflect.Struct:
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if !f.IsExported() {
				continue
			}
			if e := f.Tag.Get("enum"); e != "" {
				s, omit := v.Field(i).String(), strings.Contains(f.Tag.Get("json"), "omitempty")
				if !(s == "" && omit) && !slices.Contains(strings.Split(e, ","), s) {
					return fmt.Sprintf("%s 칸에 모르는 낱말 %.40q", f.Tag.Get("json"), s)
				}
			}
			if s := enums(v.Field(i)); s != "" {
				return s
			}
		}
	}
	return ""
}

// ParseEvidence 는 기록장의 한 줄을 읽는다. 읽지 못하면 버리지 않고 Bad로 돌려준다.
func ParseEvidence(line []byte) Evidence {
	var head struct {
		Format string `json:"format"`
	}
	_ = json.Unmarshal(line, &head)
	name, _, _ := strings.Cut(head.Format, "/")
	var e Evidence
	var err error
	switch name {
	case "drc-run":
		e.Run = &Run{}
		err = Strict(line, FormatRun, e.Run)
	case "drc-drill":
		e.Drill = &Drill{}
		err = Strict(line, FormatDrill, e.Drill)
	case "drc-check":
		e.Check = &Check{}
		err = Strict(line, FormatCheck, e.Check)
	default:
		err = fmt.Errorf("%w: 모르는 종류입니다", ErrBadData)
	}
	if err != nil {
		return Evidence{Bad: err.Error()}
	}
	return e
}

// ParseTarget 은 대상 설정을 읽고, 번호와 일정이 쓸 수 있는 것인지 본다.
func ParseTarget(data []byte) (t Target, err error) {
	if err = Strict(data, FormatTarget, &t); err != nil {
		return
	}
	return t, t.Validate()
}

func (t Target) Validate() error {
	bad := func(f string, a ...any) error { return fmt.Errorf("%w: "+f, append([]any{ErrBadData}, a...)...) }
	if !ValidID(t.ID) {
		return bad("대상 번호 %.40q", t.ID)
	}
	seen := map[string]bool{}
	for _, it := range t.Items {
		if !ValidID(it.ID) || seen[it.ID] {
			return bad("항목 번호 %.40q", it.ID)
		}
		seen[it.ID] = true
		if !it.Schedule.Valid() {
			return bad("일정 %.40q", it.Schedule.Full)
		}
		if it.Kind == "folder" && it.Scope.Path == "" || it.Kind != "folder" && it.DB == nil {
			return bad("%s에 지킬 것이 적혀 있지 않습니다", it.ID)
		}
		if it.DB != nil && it.Schedule.LogEveryMin < 1 { // 자리(슬롯)만 잡아 두고 받지 않으면 운영 DB의 디스크에 쌓인다
			return bad("%s: DB의 변경 기록은 1분보다 긴 간격으로 꼭 담아야 합니다", it.ID)
		}
		if it.Goal.RPOMin < 0 || it.Goal.RTOMin < 0 {
			return bad("목표는 0보다 작을 수 없습니다")
		}
	}
	for _, s := range t.Stores {
		if !ValidID(s.ID) || seen[s.ID] {
			return bad("보관하는 곳 번호 %.40q", s.ID)
		}
		seen[s.ID] = true
		if s.Place == PlaceFar && s.Kind != "s3" || s.Kind == "folder" && s.Path == "" || s.Kind == "s3" && (s.Bucket == "" || s.Endpoint == "") {
			return bad("보관하는 곳 %s의 주소가 적혀 있지 않습니다", s.ID)
		}
	}
	return nil
}

// ValidID 는 번호로 쓸 수 있는 글자만 받는다. 번호는 폴더 이름과 저장소 자리에 들어간다.
func ValidID(s string) bool {
	if len(s) < 2 || len(s) > 64 || !(s[0] >= 'a' && s[0] <= 'z') {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}
