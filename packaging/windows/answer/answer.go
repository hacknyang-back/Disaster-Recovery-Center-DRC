//go:build windows

// Package answer 는 시험의 정답지다. 무엇을 어디에 넣을지(경로, 크기, SHA-256)를 먼저 적고, 그다음에 자료를 만든다.
// 되살린 것은 이 목록으로만 채점한다. 모두 같은지 묻고, 목록에 없는 것이 나와도 틀린 것이다.
package answer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	win "golang.org/x/sys/windows"
)

// 되살린 쪽에 어떻게 있어야 하는가.
const (
	Same = "same" // 똑같이 있어야 한다
	Gone = "gone" // 담지 못하는 것이다. 되살린 쪽에 없어야 하고, 노아가 "못 담음"으로 세야 한다
)

type Item struct {
	Path   string `json:"path"` // "/"로 적은 상대 경로
	Kind   string `json:"kind"` // file, dir, locked, denied, readonly, hidden, junction, symlink, badname
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256,omitempty"`
	Want   string `json:"want"`
	Why    string `json:"why,omitempty"`
	seed   uint64
}

type Key struct {
	Items []Item `json:"items"`
}

func body(seed uint64, n int64) []byte {
	b := make([]byte, n)
	r := rand.New(rand.NewPCG(seed, 7))
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

// Make 는 정답지를 만든다. 아직 아무 파일도 만들지 않는다.
func Make(seed uint64) Key {
	var k Key
	add := func(path, kind string, n int64, want, why string) {
		seed++
		it := Item{Path: path, Kind: kind, Want: want, Why: why, seed: seed}
		if want == Same && kind != "dir" {
			h := sha256.Sum256(body(seed, n))
			it.Size, it.SHA256 = n, hex.EncodeToString(h[:])
		} else {
			it.Size = n
		}
		k.Items = append(k.Items, it)
	}
	dir := func(p string) { add(p, "dir", 0, Same, "") }
	file := func(p string, n int64) { add(p, "file", n, Same, "") }
	dir("거래처")
	file("거래처/계약서.txt", 1200)
	file("거래처/빈칸 있는 이름 (사본).docx", 34567)
	file("거래처/😀 이모지 🧾.txt", 77)
	file("거래처/끝에 .점이 여럿.tar.gz", 4096)
	file("거래처/[대괄호] #1 100%!.txt", 15)
	dir("장부")
	add("장부/열어 둔 장부.xlsx", "locked", 250_000, Same, "다른 프로그램이 아무도 못 읽게 열어 두었다")
	file("장부/큰 파일.bin", 24<<20)
	file("장부/빈 파일.txt", 0)
	dir("장부/빈 폴더")
	dir("장부/빈 폴더 안의")
	dir("장부/빈 폴더 안의/빈 폴더")
	add("장부/읽기 전용.pdf", "readonly", 900, Same, "")
	add("장부/숨긴 파일.dat", "hidden", 901, Same, "")
	file("장부/.kopiaignore", 6) // 엔진이 이 이름을 따라 파일을 빼면 안 된다
	file("장부/CACHEDIR.TAG", 43)
	long := "긴 경로"
	dir(long)
	for i := range 6 {
		long += fmt.Sprintf("/%d번째로 깊은 폴더이고 이름이 아주 아주 아주 아주 깁니다 정말로 깁니다", i+1)
		dir(long)
	}
	file(long+"/맨 끝의 파일.txt", 3000)
	for i := range 120 {
		file(fmt.Sprintf("거래처/송장 %03d.csv", i), int64(i*37))
	}
	add("장부/권한 없는 파일.txt", "denied", 500, Gone, "읽을 권한이 없다")
	add("거래처/정션", "junction", 0, Gone, "다른 폴더를 가리킨다. 따라가지 않는다")
	dir("위험한 이름")
	file("위험한 이름/멀쩡한 이웃.txt", 88)
	for _, n := range []string{"CON", "aux.txt", "끝의 점.", "끝의 빈칸 ", "NUL.tar.gz"} {
		add("위험한 이름/"+n, "badname", 60, Gone, "Windows가 다르게 읽는 이름이다")
	}
	return k
}

func (k Key) Save(p string) error {
	b, err := json.MarshalIndent(k, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o600)
}

func Load(p string) (k Key, err error) {
	b, err := os.ReadFile(p)
	if err == nil {
		err = json.Unmarshal(b, &k)
	}
	return
}

// Long 은 이름을 고쳐 읽지 않게 하는 경로다.
func Long(root, rel string) string {
	return `\\?\` + filepath.Clean(root) + `\` + strings.ReplaceAll(rel, "/", `\`)
}

// Plant 는 정답지대로 자료를 만든다. 정답지를 파일로 적은 다음에 부른다.
func (k Key) Plant(root string) error {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	for _, it := range k.Items {
		p := Long(root, it.Path)
		b := body(it.seed, it.Size)
		var err error
		switch it.Kind {
		case "dir":
			err = os.Mkdir(p, 0o755)
		case "junction":
			out := root + " 밖"
			if err = os.MkdirAll(out, 0o755); err == nil {
				err = os.WriteFile(filepath.Join(out, "밖의 비밀.txt"), []byte("사본에 들면 안 된다"), 0o600)
			}
			if err == nil {
				var said []byte
				if said, err = exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(root, filepath.FromSlash(it.Path)), out).CombinedOutput(); err != nil {
					err = fmt.Errorf("%w %s", err, said)
				}
			}
		case "symlink":
			err = os.Symlink("계약서.txt", p)
		default:
			err = os.WriteFile(p, b, 0o644)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", it.Path, err)
		}
		n, _ := win.UTF16PtrFromString(p)
		switch it.Kind {
		case "readonly":
			err = win.SetFileAttributes(n, win.FILE_ATTRIBUTE_READONLY)
		case "hidden":
			err = win.SetFileAttributes(n, win.FILE_ATTRIBUTE_HIDDEN|win.FILE_ATTRIBUTE_SYSTEM)
		case "denied":
			err = Deny(p)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", it.Path, err)
		}
	}
	return nil
}

// Deny 는 시스템 계정을 포함해 아무도 못 읽게 한다.
func Deny(p string) error {
	sd, err := win.SecurityDescriptorFromString("D:P(D;;GR;;;WD)(A;;FA;;;BA)(A;;FA;;;SY)")
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return win.SetNamedSecurityInfo(p, win.SE_FILE_OBJECT, win.DACL_SECURITY_INFORMATION|win.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

// Lock 은 아무도 함께 열 수 없게 파일을 연다. 닫을 때까지 다른 프로그램은 읽지 못한다.
func Lock(p string) (win.Handle, error) {
	n, err := win.UTF16PtrFromString(p)
	if err != nil {
		return 0, err
	}
	return win.CreateFile(n, win.GENERIC_READ|win.GENERIC_WRITE, 0, nil, win.OPEN_EXISTING, 0, 0)
}

// Grade 는 채점표다.
type Grade struct {
	Planted int      `json:"planted"` // 넣은 것
	Right   int      `json:"right"`   // 똑같이 돌아온 것
	NotIn   int      `json:"not_in"`  // 담지 못한다고 미리 적어 둔 것 가운데 정말 없는 것
	Missed  []string `json:"missed"`  // 있어야 하는데 없는 것
	Wrong   []string `json:"wrong"`   // 내용이 다르거나, 없어야 하는데 있는 것
}

func (g Grade) Perfect() bool {
	return len(g.Missed)+len(g.Wrong) == 0 && g.Right+g.NotIn == g.Planted && g.Planted > 0
}

func (g Grade) String() string {
	s := fmt.Sprintf("넣은 것 %d, 똑같이 돌아온 것 %d, 담지 못한다고 미리 적은 것 %d, 놓친 것 %d, 틀린 것 %d", g.Planted, g.Right, g.NotIn, len(g.Missed), len(g.Wrong))
	for _, n := range g.Missed {
		s += "\n  놓침: " + n
	}
	for _, n := range g.Wrong {
		s += "\n  틀림: " + n
	}
	return s
}

// Mark 는 되살린 폴더를 정답지로만 채점한다.
func (k Key) Mark(root string) Grade {
	g := Grade{Planted: len(k.Items)}
	known := map[string]bool{}
	for _, it := range k.Items {
		known[it.Path] = true
		st, err := os.Lstat(Long(root, it.Path))
		switch {
		case it.Want == Gone && errors.Is(err, fs.ErrNotExist):
			g.NotIn++
		case it.Want == Gone:
			g.Wrong = append(g.Wrong, it.Path+" (없어야 하는데 있다)")
		case err != nil:
			g.Missed = append(g.Missed, it.Path)
		case it.Kind == "dir":
			if st.IsDir() {
				g.Right++
			} else {
				g.Wrong = append(g.Wrong, it.Path+" (폴더가 아니다)")
			}
		default:
			h, n, err := sum(Long(root, it.Path))
			if err == nil && h == it.SHA256 && n == it.Size {
				g.Right++
			} else {
				g.Wrong = append(g.Wrong, fmt.Sprintf("%s (크기 %d/%d, %v)", it.Path, n, it.Size, err))
			}
		}
	}
	base := Long(root, "")
	_ = filepath.WalkDir(base, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			g.Wrong = append(g.Wrong, p+" "+err.Error())
			return nil
		}
		if rel := strings.ReplaceAll(strings.TrimPrefix(p, base), `\`, "/"); rel != "" && !known[rel] {
			g.Wrong = append(g.Wrong, rel+" (넣지 않은 것이다)")
		}
		return nil
	})
	slices.Sort(g.Wrong)
	return g
}

func sum(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}
