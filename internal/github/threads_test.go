package github

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/cli/go-gh/v2/pkg/api"
)

func TestGetReviewThreads(t *testing.T) {
	f := &fakeGQL{fixture: "testdata/threads.json"}
	got, truncated, err := New(f).GetReviewThreads(context.Background(), "o/r", 7)
	if err != nil {
		t.Fatal(err)
	}
	want := []ReviewThread{
		{ID: "A", Path: "a.go", Line: 10, FirstCommentID: 1234567890123, Comments: []ThreadComment{
			{Author: "alice", Body: "why?"}, {Author: "me", Body: "because", Mine: true}}},
		{ID: "B", Path: "b.go", Line: 22, Outdated: true, FirstCommentID: 99, Comments: []ThreadComment{{Body: "old"}},
			CommentsTruncated: true}, // totalCount 60 > 1 fetched
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("threads =\n%+v\nwant\n%+v", got, want)
	}
	if !truncated {
		t.Error("totalCount 101 > 3 nodes should be truncated")
	}
	if f.vars["owner"] != "o" || f.vars["name"] != "r" || f.vars["number"] != 7 {
		t.Errorf("vars = %v", f.vars)
	}
}

func TestReplyToThread(t *testing.T) {
	f := &fakeREST{}
	if err := New(nil).WithREST(f).ReplyToThread(context.Background(), "o/r", 7, 1234567890123, "Fixed."); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 || f.calls[0].method != "POST" || f.calls[0].path != "repos/o/r/pulls/7/comments/1234567890123/replies" ||
		f.calls[0].raw != `{"body":"Fixed."}` {
		t.Errorf("calls = %+v", f.calls)
	}
}

func TestReplyToThreadPostsOnceAndReturnsError(t *testing.T) {
	f := &fakeREST{errs: []error{&api.HTTPError{StatusCode: 502, Message: "Bad Gateway"}}}
	err := New(nil).WithREST(f).ReplyToThread(context.Background(), "o/r", 7, 5, "Fixed.")
	if err == nil || !strings.Contains(err.Error(), "reply to thread") || len(f.calls) != 1 {
		t.Errorf("err = %v, calls = %d; want one attempt and an error", err, len(f.calls))
	}
}
