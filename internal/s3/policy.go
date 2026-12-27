package s3

import (
	"encoding/json"
	"strings"
)

// Beside 는 저장소 자리 옆의 다른 자리다. 엔진이 자기 자리의 모든 이름을 읽으므로, 우리 것은 그 안에 두지 않는다.
func Beside(prefix, what string) string { return strings.TrimSuffix(prefix, "/") + "-" + what + "/" }

// 열쇠마다 할 수 있는 일(DESIGN 7.3). 지우기는 정리 열쇠에만 있고, 그것은 어느 컴퓨터에도 두지 않는다.
var (
	bucketCan = map[string][]string{
		"up":    {"s3:ListBucket", "s3:GetBucketVersioning", "s3:GetBucketObjectLockConfiguration"},
		"read":  {"s3:ListBucket", "s3:ListBucketVersions", "s3:GetBucketVersioning", "s3:GetBucketObjectLockConfiguration"},
		"lock":  {"s3:ListBucket", "s3:ListBucketVersions", "s3:GetBucketVersioning", "s3:GetBucketObjectLockConfiguration"},
		"clean": {"s3:ListBucket", "s3:ListBucketVersions"},
	}
	objectCan = map[string][]string{
		"up":    {"s3:PutObject", "s3:GetObject"},
		"read":  {"s3:GetObject", "s3:GetObjectVersion"},
		"lock":  {"s3:GetObjectRetention", "s3:PutObjectRetention"},
		"clean": {"s3:PutObject", "s3:GetObject", "s3:GetObjectVersion", "s3:DeleteObject", "s3:DeleteObjectVersion", "s3:GetObjectRetention", "s3:PutObjectRetention"},
	}
)

// Roles 는 열쇠의 이름과 순서다.
var Roles = []string{"up", "read", "lock", "clean"}

type statement struct {
	Sid       string   `json:"Sid"`
	Effect    string   `json:"Effect"`
	Principal any      `json:"Principal,omitempty"`
	Action    []string `json:"Action"`
	Resource  []string `json:"Resource"`
	Condition any      `json:"Condition,omitempty"`
}

func doc(l []statement) string {
	b, _ := json.MarshalIndent(map[string]any{"Version": "2012-10-17", "Statement": l}, "", " ")
	return string(b)
}

func statements(role, bucket, prefix string) []statement {
	// 자리와 그 옆의 우리 것만. "shop*"라고 적으면 옆 대상인 "shop2"까지 열린다
	places := []string{"arn:aws:s3:::" + bucket + "/" + strings.TrimSuffix(prefix, "/") + "/*"}
	for _, w := range []string{"check", "head", "done"} {
		places = append(places, "arn:aws:s3:::"+bucket+"/"+Beside(prefix, w)+"*")
	}
	list := statement{Sid: role + "Bucket", Effect: "Allow", Action: bucketCan[role], Resource: []string{"arn:aws:s3:::" + bucket}}
	return []statement{list, {Sid: role + "Object", Effect: "Allow", Action: objectCan[role], Resource: places}}
}

// UserPolicy 는 사람(IAM 사용자)에게 붙이는 권한 문서다. AWS에서 쓴다.
// 목록 보기는 통 전체에 걸린다. 자리마다 좁히는 조건은 회사마다 달라 넣지 않았다. 남의 자리의 이름은 보이지만 내용은 못 읽는다.
// 잠금 지기 열쇠를 빼앗겨도 수십 년을 잠가 요금을 물리지 못하게, 한 번에 40일까지만 늘리게 한다. 통에 붙이는 문서에는 넣지 않았다. 이 조건을 모르는 저장소가 있다.
func UserPolicy(role, bucket, prefix string) string {
	l := statements(role, bucket, prefix)
	if role == "lock" {
		o := l[1]
		l[1].Action = []string{"s3:GetObjectRetention"}
		o.Sid, o.Action = role+"Extend", []string{"s3:PutObjectRetention"}
		o.Condition = map[string]any{"NumericLessThanEquals": map[string]string{"s3:object-lock-remaining-retention-days": "40"}}
		l = append(l, o)
	}
	return doc(l)
}

// Policy 는 통에 붙이는 권한 문서다. users는 열쇠의 이름마다 그 계정이다.
func Policy(bucket, prefix string, users map[string]string) string {
	var l []statement
	for _, r := range Roles {
		if users[r] == "" {
			continue
		}
		for _, s := range statements(r, bucket, prefix) {
			s.Principal = map[string][]string{"AWS": {users[r]}}
			l = append(l, s)
		}
	}
	return doc(l)
}
