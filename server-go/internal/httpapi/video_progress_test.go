package httpapi

import (
    "net/http/httptest"
    "strings"
    "testing"
)

func TestReadVideoProgress(t *testing.T) {
    for _, tc := range []struct{ body string; ok bool }{
        {`{"position":0,"completed":false}`, true},
        {`{"position":1000,"completed":true}`, true},
        {`{"position":-1,"completed":false}`, false},
        {`{"position":0}`, false},
        {`{"completed":false}`, false},
        {`{"position":0,"completed":false,"profile_id":"other"}`, false},
        {`{"position":0,"completed":false} {}`, false},
    } {
        w := httptest.NewRecorder()
        _, ok := readVideoProgress(w, httptest.NewRequest("PUT", "/progress", strings.NewReader(tc.body)))
        if ok != tc.ok || !ok && w.Code != 400 {
            t.Fatalf("%s: got %v / %d", tc.body, ok, w.Code)
        }
    }
}
