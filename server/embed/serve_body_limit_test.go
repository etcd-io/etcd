// Copyright 2026 The etcd Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package embed

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLimitGatewayBody(t *testing.T) {
	const maxBytes = 1024
	readHandler := http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(rw, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		if err != nil {
			t.Errorf("unexpected read error: %v", err)
			http.Error(rw, "read error", http.StatusInternalServerError)
			return
		}
		rw.WriteHeader(http.StatusOK)
	})

	tests := []struct {
		name       string
		path       string
		body       string
		wantStatus int
	}{
		{
			name:       "small gateway request passes",
			path:       "/v3/kv/range",
			body:       strings.Repeat("a", maxBytes),
			wantStatus: http.StatusOK,
		},
		{
			name:       "oversized gateway request is rejected",
			path:       "/v3/kv/range",
			body:       strings.Repeat("a", maxBytes+maxBytes/2+1),
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		{
			name:       "non-gateway path is not limited",
			path:       "/health",
			body:       strings.Repeat("a", maxBytes*4),
			wantStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
			rw := httptest.NewRecorder()
			limitGatewayBody(rw, req, maxBytes)
			readHandler.ServeHTTP(rw, req)
			if rw.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rw.Code, tt.wantStatus)
			}
		})
	}
}
