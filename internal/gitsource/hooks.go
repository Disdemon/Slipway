package gitsource

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// HookProvider names the git host that sent a webhook delivery, from its
// headers: Gitea and Forgejo also send GitHub's, so theirs come first.
func HookProvider(h http.Header) string {
	switch {
	case h.Get("X-Gitea-Event") != "" || h.Get("X-Forgejo-Event") != "":
		return Gitea
	case h.Get("X-Gitlab-Event") != "":
		return GitLab
	case h.Get("X-Event-Key") != "":
		return Bitbucket
	case h.Get("X-GitHub-Event") != "":
		return GitHub
	}
	return ""
}

// VerifyHook checks a delivery's secret the way its host sends it: GitLab
// sends the secret itself; the others sign the body with HMAC-SHA256.
func VerifyHook(provider, secret string, h http.Header, body []byte) bool {
	if secret == "" {
		return false
	}
	switch provider {
	case GitHub:
		return VerifySignature(secret, body, h.Get("X-Hub-Signature-256"))
	case GitLab:
		got := h.Get("X-Gitlab-Token")
		return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(secret)) == 1
	case Gitea:
		sig := h.Get("X-Gitea-Signature")
		if sig == "" {
			sig = h.Get("X-Forgejo-Signature")
		}
		return hexMAC(secret, body, sig)
	case Bitbucket:
		sig, ok := strings.CutPrefix(h.Get("X-Hub-Signature"), "sha256=")
		return ok && hexMAC(secret, body, sig)
	}
	return false
}

func hexMAC(secret string, body []byte, sig string) bool {
	got, err := hex.DecodeString(sig)
	if err != nil || len(got) == 0 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// Hook is a webhook delivery, whatever host sent it.
type Hook struct {
	// Pushes are the branches a push changed: Bitbucket sends several in
	// one delivery.
	Pushes []Push
	// Change is a merge or pull request that was opened, pushed to or
	// closed.
	Change *Change
	// Checked is a commit whose checks changed.
	Checked *CheckedCommit
	// Ping is a host's test delivery.
	Ping bool
	// Ignored says why DokForge does nothing with the delivery.
	Ignored string
}

// CheckedCommit is a commit a host says a status, check or pipeline changed
// on. It only says when to look: what the checks say is read from the host.
type CheckedCommit struct {
	// Repository is the repository's https clone URL.
	Repository string
	Commit     string
}

// checked is a delivery about a commit's checks.
func checked(repository, commit string) (Hook, error) {
	if repository == "" || commit == "" {
		return Hook{}, fmt.Errorf("the payload names no repository and commit")
	}
	return Hook{Checked: &CheckedCommit{Repository: repository, Commit: strings.ToLower(commit)}}, nil
}

// dokforgeShaped reports whether a status is named as DokForge names its own,
// dokforge/<project>/<service> with perhaps an environment between. Deliveries
// about those are left to polling; which statuses a gate counts is decided
// when the checks are read.
func dokforgeShaped(context string) bool {
	rest, ok := strings.CutPrefix(context, OwnStatusPrefix)
	n := strings.Count(rest, "/")
	return ok && (n == 1 || n == 2)
}

// statusHook reads a status event of GitHub, Gitea or Forgejo. DokForge's own
// statuses are no news to it.
func statusHook(body []byte) (Hook, error) {
	var e struct {
		SHA        string `json:"sha"`
		Context    string `json:"context"`
		Repository struct {
			FullName string `json:"full_name"`
			CloneURL string `json:"clone_url"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		return Hook{}, fmt.Errorf("the payload is not a status event")
	}
	if dokforgeShaped(e.Context) {
		return ignored("%s is DokForge's own status", e.Context), nil
	}
	repo := e.Repository.CloneURL
	if repo == "" && e.Repository.FullName != "" {
		repo = "https://github.com/" + e.Repository.FullName + ".git"
	}
	return checked(repo, e.SHA)
}

// Push is a push to one ref.
type Push struct {
	// Repository is the repository's https clone URL.
	Repository string
	Ref        string
	// Before is the commit the ref had; empty or zeros for a new branch.
	Before  string
	After   string
	Deleted bool
	Title   string
	// Message is the pushed commit's whole message.
	Message string
	// Files are the files the push changed, as the delivery lists them.
	// Listed says the list is known to be all of them; see PushFiles.
	Files  []string
	Listed bool
}

// maxPayloadCommits is the most commits GitHub lists in a push event.
const maxPayloadCommits = 2048

// payloadCommit is a commit as GitHub, GitLab, Gitea and Forgejo list it in
// a push.
type payloadCommit struct {
	Added    []string `json:"added"`
	Removed  []string `json:"removed"`
	Modified []string `json:"modified"`
}

// changedFiles are the files a delivery's commits name, each once.
func changedFiles(commits []payloadCommit) []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range commits {
		for _, list := range [][]string{c.Added, c.Removed, c.Modified} {
			for _, f := range list {
				if !seen[f] {
					seen[f] = true
					out = append(out, f)
				}
			}
		}
	}
	return out
}

// noCommit reports whether a hash stands for no commit: empty, or zeros as
// for a new or deleted branch.
func noCommit(sha string) bool { return strings.Trim(sha, "0") == "" }

// Change is a merge request (GitLab) or pull request (the rest).
type Change struct {
	// Action is open (or reopened), update (new commits) or close.
	Action string
	Merged bool
	Number int
	Title  string
	URL    string
	// Author is the author's login; AuthorID is what CanWrite takes: the
	// login on GitHub and Gitea, the user ID on GitLab, the account ID on
	// Bitbucket.
	Author   string
	AuthorID string
	// HeadBranch and HeadSHA are the request's source; HeadSHA may be
	// short (Bitbucket).
	HeadBranch string
	HeadSHA    string
	// HeadRepoURL is the source repository's https clone URL.
	HeadRepoURL string
	// HeadMessage is the head commit's message, when the delivery has it:
	// only GitLab's does.
	HeadMessage string
	BaseBranch  string
	// BaseRepo is the target repository's path, such as group/project;
	// BaseRepoURL its https clone URL.
	BaseRepo    string
	BaseRepoURL string
	FromFork    bool
}

// Change actions.
const (
	ChangeOpen   = "open"
	ChangeUpdate = "update"
	ChangeClose  = "close"
)

// ParseHook reads a delivery from a host.
func ParseHook(provider string, h http.Header, body []byte) (Hook, error) {
	switch provider {
	case GitHub:
		return parseGitHub(h.Get("X-GitHub-Event"), body)
	case GitLab:
		return parseGitLab(h.Get("X-Gitlab-Event"), body)
	case Gitea:
		ev := h.Get("X-Gitea-Event")
		if ev == "" {
			ev = h.Get("X-Forgejo-Event")
		}
		return parseGitea(ev, body)
	case Bitbucket:
		return parseBitbucket(h.Get("X-Event-Key"), body)
	}
	return Hook{}, fmt.Errorf("not a delivery from GitHub, GitLab, Gitea, Forgejo or Bitbucket")
}

func ignored(format string, args ...any) Hook {
	return Hook{Ignored: fmt.Sprintf(format, args...)}
}

func parseGitHub(event string, body []byte) (Hook, error) {
	switch event {
	case "ping":
		return Hook{Ping: true}, nil
	case "push":
		var e PushEvent
		if err := json.Unmarshal(body, &e); err != nil {
			return Hook{}, fmt.Errorf("the payload is not a push event")
		}
		return Hook{Pushes: []Push{e.Neutral()}}, nil
	case "pull_request":
		var e PullRequestEvent
		if err := json.Unmarshal(body, &e); err != nil || e.Number < 1 {
			return Hook{}, fmt.Errorf("the payload is not a pull request event")
		}
		c, why := e.Neutral()
		if c == nil {
			return ignored("%s", why), nil
		}
		return Hook{Change: c}, nil
	case "status":
		return statusHook(body)
	case "check_run", "check_suite":
		type check struct {
			HeadSHA string `json:"head_sha"`
		}
		var e struct {
			Run        check `json:"check_run"`
			Suite      check `json:"check_suite"`
			Repository struct {
				FullName string `json:"full_name"`
				CloneURL string `json:"clone_url"`
			} `json:"repository"`
		}
		if err := json.Unmarshal(body, &e); err != nil {
			return Hook{}, fmt.Errorf("the payload is not a %s event", event)
		}
		repo := e.Repository.CloneURL
		if repo == "" && e.Repository.FullName != "" {
			repo = "https://github.com/" + e.Repository.FullName + ".git"
		}
		return checked(repo, cmpState(e.Run.HeadSHA, e.Suite.HeadSHA))
	}
	return ignored("DokForge acts on push, pull_request and check events, not %q", event), nil
}

// Neutral is the push as any host's. Its file list counts as whole only for
// GitHub's delivery of an ordinary push: not a new branch, not a force push,
// which can drop changes without listing them, and not one with more commits
// than GitHub lists.
func (e PushEvent) Neutral() Push {
	repo := e.Repository.CloneURL
	if repo == "" && e.Repository.FullName != "" {
		repo = "https://github.com/" + e.Repository.FullName + ".git"
	}
	p := Push{Repository: repo, Ref: e.Ref, Before: e.Before, After: e.After, Deleted: e.Deleted, Title: e.Title(),
		Files: changedFiles(e.Commits)}
	if e.HeadCommit != nil {
		p.Message = e.HeadCommit.Message
	}
	p.Listed = !e.Forced && !e.Created && !noCommit(e.Before) && len(e.Commits) > 0 && len(e.Commits) < maxPayloadCommits
	return p
}

// Neutral is the pull request as any host's; nil, with why, for an action
// DokForge ignores.
func (e PullRequestEvent) Neutral() (*Change, string) {
	pr := e.PullRequest
	c := &Change{Number: e.Number, Title: pr.Title, URL: pr.HTMLURL, Author: pr.User.Login, AuthorID: pr.User.Login,
		HeadBranch: strings.TrimPrefix(pr.Head.Ref, "refs/heads/"), HeadSHA: pr.Head.SHA,
		BaseBranch: strings.TrimPrefix(pr.Base.Ref, "refs/heads/"), BaseRepo: pr.Base.Repo.FullName,
		BaseRepoURL: "https://github.com/" + pr.Base.Repo.FullName + ".git", FromFork: e.FromFork(), Merged: pr.Merged}
	if pr.Head.Repo != nil {
		c.HeadRepoURL = "https://github.com/" + pr.Head.Repo.FullName + ".git"
	}
	switch e.Action {
	case "opened", "reopened":
		c.Action = ChangeOpen
	case "synchronize":
		c.Action = ChangeUpdate
	case "closed":
		c.Action = ChangeClose
	default:
		return nil, fmt.Sprintf("DokForge acts on pull requests opened, reopened, pushed to and closed, not %q", e.Action)
	}
	return c, ""
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}

func parseGitLab(event string, body []byte) (Hook, error) {
	switch event {
	case "Push Hook":
		var e struct {
			Ref         string  `json:"ref"`
			Before      string  `json:"before"`
			After       string  `json:"after"`
			CheckoutSHA *string `json:"checkout_sha"`
			Project     struct {
				HTTPURL string `json:"git_http_url"`
			} `json:"project"`
			Total   int `json:"total_commits_count"`
			Commits []struct {
				ID      string `json:"id"`
				Message string `json:"message"`
				payloadCommit
			} `json:"commits"`
		}
		if err := json.Unmarshal(body, &e); err != nil || e.Project.HTTPURL == "" {
			return Hook{}, fmt.Errorf("the payload is not a push event")
		}
		p := Push{Repository: e.Project.HTTPURL, Ref: e.Ref, Before: e.Before, After: e.After,
			Deleted: noCommit(e.After) || (e.CheckoutSHA == nil && len(e.Commits) == 0)}
		var commits []payloadCommit
		for _, c := range e.Commits {
			commits = append(commits, c.payloadCommit)
			if c.ID == e.After {
				p.Title, p.Message = firstLine(c.Message), c.Message
			}
		}
		// GitLab lists the newest 20 commits and counts them all.
		p.Files = changedFiles(commits)
		p.Listed = !noCommit(e.Before) && len(e.Commits) > 0 && e.Total == len(e.Commits)
		return Hook{Pushes: []Push{p}}, nil
	case "Merge Request Hook":
		var e struct {
			User struct {
				Username string `json:"username"`
			} `json:"user"`
			Attrs struct {
				IID          int     `json:"iid"`
				Action       string  `json:"action"`
				Title        string  `json:"title"`
				URL          string  `json:"url"`
				AuthorID     int64   `json:"author_id"`
				SourceBranch string  `json:"source_branch"`
				TargetBranch string  `json:"target_branch"`
				SourceID     int64   `json:"source_project_id"`
				TargetID     int64   `json:"target_project_id"`
				OldRev       *string `json:"oldrev"`
				LastCommit   struct {
					ID      string `json:"id"`
					Message string `json:"message"`
				} `json:"last_commit"`
				Source struct {
					HTTPURL string `json:"git_http_url"`
				} `json:"source"`
				Target struct {
					HTTPURL string `json:"git_http_url"`
					Path    string `json:"path_with_namespace"`
				} `json:"target"`
			} `json:"object_attributes"`
		}
		if err := json.Unmarshal(body, &e); err != nil || e.Attrs.IID < 1 {
			return Hook{}, fmt.Errorf("the payload is not a merge request event")
		}
		a := e.Attrs
		c := &Change{Number: a.IID, Title: a.Title, URL: a.URL, Author: e.User.Username, AuthorID: strconv.FormatInt(a.AuthorID, 10),
			HeadBranch: a.SourceBranch, HeadSHA: a.LastCommit.ID, HeadRepoURL: a.Source.HTTPURL, BaseBranch: a.TargetBranch,
			HeadMessage: a.LastCommit.Message,
			BaseRepo:    a.Target.Path, BaseRepoURL: a.Target.HTTPURL, FromFork: a.SourceID != a.TargetID}
		switch a.Action {
		case "open", "reopen":
			c.Action = ChangeOpen
		case "update":
			if a.OldRev == nil || *a.OldRev == "" {
				return ignored("merge request !%d was edited without new commits", a.IID), nil
			}
			c.Action = ChangeUpdate
		case "close":
			c.Action = ChangeClose
		case "merge":
			c.Action, c.Merged = ChangeClose, true
		default:
			return ignored("DokForge acts on merge requests opened, reopened, pushed to, merged and closed, not %q", a.Action), nil
		}
		return Hook{Change: c}, nil
	case "Pipeline Hook":
		var e struct {
			Attrs struct {
				SHA string `json:"sha"`
			} `json:"object_attributes"`
			Project struct {
				HTTPURL string `json:"git_http_url"`
			} `json:"project"`
		}
		if err := json.Unmarshal(body, &e); err != nil {
			return Hook{}, fmt.Errorf("the payload is not a pipeline event")
		}
		return checked(e.Project.HTTPURL, e.Attrs.SHA)
	}
	return ignored("DokForge acts on push, merge request and pipeline events, not %q", event), nil
}

func parseGitea(event string, body []byte) (Hook, error) {
	switch event {
	case "push":
		var e PushEvent
		if err := json.Unmarshal(body, &e); err != nil || e.Repository.CloneURL == "" {
			return Hook{}, fmt.Errorf("the payload is not a push event")
		}
		p := e.Neutral()
		p.Deleted = p.Deleted || noCommit(p.After) // Gitea marks a deleted branch so
		// Gitea lists only the first few commits, five unless its
		// FEED_MAX_COMMIT_NUM says otherwise, and counts them all.
		p.Listed = !noCommit(p.Before) && len(e.Commits) > 0 && e.TotalCommits == len(e.Commits)
		return Hook{Pushes: []Push{p}}, nil
	case "pull_request":
		var e struct {
			Action      string `json:"action"`
			Number      int    `json:"number"`
			PullRequest struct {
				Title   string `json:"title"`
				HTMLURL string `json:"html_url"`
				Merged  bool   `json:"merged"`
				User    struct {
					Login string `json:"login"`
				} `json:"user"`
				Head struct {
					Ref    string `json:"ref"`
					SHA    string `json:"sha"`
					RepoID int64  `json:"repo_id"`
					Repo   *struct {
						CloneURL string `json:"clone_url"`
					} `json:"repo"`
				} `json:"head"`
				Base struct {
					Ref    string `json:"ref"`
					RepoID int64  `json:"repo_id"`
					Repo   struct {
						FullName string `json:"full_name"`
						CloneURL string `json:"clone_url"`
					} `json:"repo"`
				} `json:"base"`
			} `json:"pull_request"`
		}
		if err := json.Unmarshal(body, &e); err != nil || e.Number < 1 {
			return Hook{}, fmt.Errorf("the payload is not a pull request event")
		}
		pr := e.PullRequest
		c := &Change{Number: e.Number, Title: pr.Title, URL: pr.HTMLURL, Author: pr.User.Login, AuthorID: pr.User.Login,
			HeadBranch: pr.Head.Ref, HeadSHA: pr.Head.SHA, BaseBranch: pr.Base.Ref, BaseRepo: pr.Base.Repo.FullName,
			BaseRepoURL: pr.Base.Repo.CloneURL, Merged: pr.Merged,
			FromFork: pr.Head.Repo == nil || pr.Head.RepoID != pr.Base.RepoID}
		if pr.Head.Repo != nil {
			c.HeadRepoURL = pr.Head.Repo.CloneURL
		}
		switch e.Action {
		case "opened", "reopened":
			c.Action = ChangeOpen
		case "synchronized":
			c.Action = ChangeUpdate
		case "closed":
			c.Action = ChangeClose
		default:
			return ignored("DokForge acts on pull requests opened, reopened, pushed to and closed, not %q", e.Action), nil
		}
		return Hook{Change: c}, nil
	case "status":
		return statusHook(body)
	}
	return ignored("DokForge acts on push, pull_request and status events, not %q", event), nil
}

type bitbucketRepo struct {
	FullName string `json:"full_name"`
}

func (r bitbucketRepo) url() string { return "https://bitbucket.org/" + r.FullName + ".git" }

func parseBitbucket(event string, body []byte) (Hook, error) {
	type ref struct {
		Type   string `json:"type"`
		Name   string `json:"name"`
		Target struct {
			Hash    string `json:"hash"`
			Message string `json:"message"`
		} `json:"target"`
	}
	switch event {
	case "repo:push":
		var e struct {
			Repository bitbucketRepo `json:"repository"`
			Push       struct {
				Changes []struct {
					New *ref `json:"new"`
					Old *ref `json:"old"`
				} `json:"changes"`
			} `json:"push"`
		}
		if err := json.Unmarshal(body, &e); err != nil || e.Repository.FullName == "" {
			return Hook{}, fmt.Errorf("the payload is not a push event")
		}
		var h Hook
		for _, ch := range e.Push.Changes {
			switch {
			case ch.New != nil && ch.New.Type == "branch":
				p := Push{Repository: e.Repository.url(), Ref: "refs/heads/" + ch.New.Name,
					After: ch.New.Target.Hash, Title: firstLine(ch.New.Target.Message), Message: ch.New.Target.Message}
				if ch.Old != nil {
					p.Before = ch.Old.Target.Hash
				}
				// Bitbucket names no files: PushFiles asks its API.
				h.Pushes = append(h.Pushes, p)
			case ch.New == nil && ch.Old != nil && ch.Old.Type == "branch":
				h.Pushes = append(h.Pushes, Push{Repository: e.Repository.url(), Ref: "refs/heads/" + ch.Old.Name, Deleted: true})
			}
		}
		if len(h.Pushes) == 0 {
			return ignored("the push changed no branch"), nil
		}
		return h, nil
	case "pullrequest:created", "pullrequest:updated", "pullrequest:fulfilled", "pullrequest:rejected":
		type side struct {
			Branch struct {
				Name string `json:"name"`
			} `json:"branch"`
			Commit struct {
				Hash string `json:"hash"`
			} `json:"commit"`
			Repository bitbucketRepo `json:"repository"`
		}
		var e struct {
			PullRequest struct {
				ID     int    `json:"id"`
				Title  string `json:"title"`
				Author struct {
					Nickname  string `json:"nickname"`
					AccountID string `json:"account_id"`
				} `json:"author"`
				Source      side `json:"source"`
				Destination side `json:"destination"`
				Links       struct {
					HTML struct {
						Href string `json:"href"`
					} `json:"html"`
				} `json:"links"`
			} `json:"pullrequest"`
		}
		if err := json.Unmarshal(body, &e); err != nil || e.PullRequest.ID < 1 {
			return Hook{}, fmt.Errorf("the payload is not a pull request event")
		}
		pr := e.PullRequest
		c := &Change{Number: pr.ID, Title: pr.Title, URL: pr.Links.HTML.Href, Author: pr.Author.Nickname, AuthorID: pr.Author.AccountID,
			HeadBranch: pr.Source.Branch.Name, HeadSHA: pr.Source.Commit.Hash, HeadRepoURL: pr.Source.Repository.url(),
			BaseBranch: pr.Destination.Branch.Name, BaseRepo: pr.Destination.Repository.FullName,
			BaseRepoURL: pr.Destination.Repository.url(),
			FromFork:    !strings.EqualFold(pr.Source.Repository.FullName, pr.Destination.Repository.FullName)}
		switch event {
		case "pullrequest:created":
			c.Action = ChangeOpen
		case "pullrequest:updated":
			// Edits arrive here too; the same commit again changes nothing.
			c.Action = ChangeUpdate
		case "pullrequest:fulfilled":
			c.Action, c.Merged = ChangeClose, true
		default:
			c.Action = ChangeClose
		}
		return Hook{Change: c}, nil
	case "repo:commit_status_created", "repo:commit_status_updated":
		var e struct {
			Repository bitbucketRepo `json:"repository"`
			Status     struct {
				Key   string `json:"key"`
				Name  string `json:"name"`
				Links struct {
					Commit struct {
						Href string `json:"href"`
					} `json:"commit"`
				} `json:"links"`
			} `json:"commit_status"`
		}
		if err := json.Unmarshal(body, &e); err != nil || e.Repository.FullName == "" {
			return Hook{}, fmt.Errorf("the payload is not a commit status event")
		}
		if dokforgeShaped(e.Status.Key) || dokforgeShaped(e.Status.Name) {
			return ignored("%s is DokForge's own status", e.Status.Name), nil
		}
		href := e.Status.Links.Commit.Href
		return checked(e.Repository.url(), href[strings.LastIndexByte(href, '/')+1:])
	}
	return ignored("DokForge acts on repo:push, pull request and commit status events, not %q", event), nil
}
