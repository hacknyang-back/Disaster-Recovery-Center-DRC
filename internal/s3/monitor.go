//go:build !noahmeasure

package s3

import "net/http"

func monitorResponse(*http.Response) {}
