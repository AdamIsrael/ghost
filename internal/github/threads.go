package github

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// NitPrefix starts the body of a nit comment Ghost posts. Ghost writes it
// and recognises its own nit threads by it, so both must use this constant.
const NitPrefix = "**Nit:** "

// OpenThread is an unresolved review thread on a PR. OwnNit is set when the
// viewer started it with a nit comment (which doesn't block approval).
type OpenThread struct {
	ID     string
	OwnNit bool
}

type ThreadComment struct {
	Author, Body string
	Mine         bool // written by the viewer
}

// ReviewThread is an unresolved review thread with its comments.
type ReviewThread struct {
	ID, Path       string
	Line           int // the thread's line; the original line when outdated
	Outdated       bool
	FirstCommentID int64 // REST id of the thread's first comment, for replies
	Comments       []ThreadComment
	// CommentsTruncated means the thread has more comments than were
	// fetched (the first 50), so a later one, such as Ghost's own earlier
	// reply, may be missing from Comments.
	CommentsTruncated bool
}

const threadsQuery = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      reviewThreads(first: 100) { totalCount nodes { id isResolved isOutdated path line originalLine comments(first: 50) { totalCount nodes { fullDatabaseId viewerDidAuthor author { login } body } } } }
    }
  }
}`

type threadsResponse struct {
	Repository *struct {
		PullRequest *struct {
			ReviewThreads struct {
				TotalCount int `json:"totalCount"`
				Nodes      []struct {
					ID           string `json:"id"`
					IsResolved   bool   `json:"isResolved"`
					IsOutdated   bool   `json:"isOutdated"`
					Path         string `json:"path"`
					Line         *int   `json:"line"`
					OriginalLine *int   `json:"originalLine"`
					Comments     struct {
						TotalCount int `json:"totalCount"`
						Nodes      []struct {
							FullDatabaseID  string `json:"fullDatabaseId"`
							ViewerDidAuthor bool   `json:"viewerDidAuthor"`
							Author          *struct {
								Login string `json:"login"`
							} `json:"author"`
							Body string `json:"body"`
						} `json:"nodes"`
					} `json:"comments"`
				} `json:"nodes"`
			} `json:"reviewThreads"`
		} `json:"pullRequest"`
	} `json:"repository"`
}

// GetReviewThreads returns the PR's unresolved review threads (of the first
// 100). The bool reports that GitHub has more threads than were fetched.
func (c *Client) GetReviewThreads(ctx context.Context, repo string, number int) ([]ReviewThread, bool, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return nil, false, fmt.Errorf("repo %q is not owner/name", repo)
	}
	var resp threadsResponse
	vars := map[string]interface{}{"owner": owner, "name": name, "number": number}
	err := c.retry(ctx, func() error {
		resp = threadsResponse{}
		return c.gql.DoWithContext(ctx, threadsQuery, vars, &resp)
	})
	if err != nil {
		return nil, false, fmt.Errorf("review threads %s#%d: %w", repo, number, err)
	}
	if resp.Repository == nil || resp.Repository.PullRequest == nil {
		return nil, false, fmt.Errorf("%s#%d not found", repo, number)
	}
	rt := resp.Repository.PullRequest.ReviewThreads
	var out []ReviewThread
	for _, n := range rt.Nodes {
		if n.IsResolved {
			continue
		}
		t := ReviewThread{ID: n.ID, Path: n.Path, Outdated: n.IsOutdated,
			CommentsTruncated: n.Comments.TotalCount > len(n.Comments.Nodes)}
		switch {
		case n.Line != nil:
			t.Line = *n.Line
		case n.OriginalLine != nil:
			t.Line = *n.OriginalLine
		}
		for i, cm := range n.Comments.Nodes {
			tc := ThreadComment{Body: cm.Body, Mine: cm.ViewerDidAuthor}
			if cm.Author != nil {
				tc.Author = cm.Author.Login
			}
			t.Comments = append(t.Comments, tc)
			if i == 0 {
				id, err := strconv.ParseInt(cm.FullDatabaseID, 10, 64)
				if err != nil {
					return nil, false, fmt.Errorf("review threads %s#%d: bad comment id %q", repo, number, cm.FullDatabaseID)
				}
				t.FirstCommentID = id
			}
		}
		out = append(out, t)
	}
	return out, rt.TotalCount > len(rt.Nodes), nil
}

// ReplyToThread replies to the review thread whose first comment is commentID.
func (c *Client) ReplyToThread(ctx context.Context, repo string, number int, commentID int64, body string) error {
	path := fmt.Sprintf("repos/%s/pulls/%d/comments/%d/replies", repo, number, commentID)
	if err := c.post(ctx, path, map[string]string{"body": body}); err != nil {
		return fmt.Errorf("reply to thread: %w", err)
	}
	return nil
}
