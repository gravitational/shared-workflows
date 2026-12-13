/*
Copyright 2021 Gravitational, Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package review

import (
	"encoding/json"
	"log"
	"math/rand"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gravitational/shared-workflows/bot/internal/env"
	"github.com/gravitational/shared-workflows/bot/internal/github"

	"github.com/gravitational/trace"
)

const (
	// Dependabot is the GitHub's bot author/account name.
	// See https://github.com/dependabot.
	Dependabot = "dependabot[bot]"
	// RenovateBotPrivate is the name of the app that runs the Renovate action in
	// private repos(teleport.e).
	RenovateBotPrivate = "private-renovate-gha[bot]"
	// RenovateBotPublic is the name of the app that runs the Renovate action in
	// public repos(teleport).
	RenovateBotPublic = "teleport-renovate[bot]"
	// PostReleaseBot is the name of the bot user that creates post-release PRs
	// such as AMI and docs version updates.
	PostReleaseBot = "teleport-post-release-automation[bot]"
	// EmptyReviewers is a sentinel value used when the CLI flag is absent/empty
	EmptyReviewers = "{}"
)

var (
	// singleApproverPaths defines paths in cloud or core repos that only require a single approver.
	// The map key is the repo (cloud|core) and the value is a list of paths.
	singleApproverPaths = map[string][]string{
		"cloud": {
			"deploy/fluxcd/config/values.yaml",
			"deploy/fluxcd/config/*/values.yaml",
			"deploy/fluxcd/config/*/*/values.yaml",
			"deploy/fluxcd/config/*/*/*/values.yaml",
			"deploy/fluxcd/src/platform/*/*values.helm.yaml",
			"deploy/fluxcd/src/platform/*/*helmrelease*.yaml",
			"deploy/fluxcd/src/platform/*/*/*values.helm.yaml",
			"deploy/fluxcd/src/platform/*/*/*helmrelease*.yaml",
		},
	}

	// singleApproverAuthors defines pull request authors in cloud or core repos that only
	// require a single approver. The map key is the repo (cloud|core) and the
	// value is a list of authors. BOTS ONLY - DO NOT INCLUDE EMPLOYEE GITHUB HANDLES.
	singleApproverAuthors = map[string][]string{
		"cloud": {Dependabot, RenovateBotPrivate, RenovateBotPublic},
	}

	// noApprovalRequiredPaths defines repository paths eligible for zero approvals.
	// Every changed file must match, and the author must be in noApprovalRequiredAuthors.
	noApprovalRequiredPaths = map[string][]string{
		"cloud": {
			"tenantoperator/beamservice/beam/requirements.txt",
			"tenantoperator/beamservice/beam/Dockerfile",
		},
	}

	// noApprovalRequiredAuthors defines repository authors eligible for zero approvals.
	// BOTS ONLY - DO NOT INCLUDE EMPLOYEE GITHUB HANDLES.
	noApprovalRequiredAuthors = map[string][]string{
		"cloud": {Dependabot, RenovateBotPrivate, RenovateBotPublic},
	}
)

// SingleApproverPaths returns repository paths that only require a single approver.
func SingleApproverPaths(repository string) []string {
	return singleApproverPaths[repository]
}

// SingleApproverAuthors returns a list of authors that only require a single approver.
func SingleApproverAuthors(repository string) []string {
	return singleApproverAuthors[repository]
}

// NoApprovalRequiredPaths returns repository paths eligible for zero approvals.
func NoApprovalRequiredPaths(repository string) []string {
	return noApprovalRequiredPaths[repository]
}

// NoApprovalRequiredAuthors returns repository authors eligible for zero approvals.
func NoApprovalRequiredAuthors(repository string) []string {
	return noApprovalRequiredAuthors[repository]
}

// NoApprovalRequired reports whether both the author and every changed file
// qualify for zero approvals in the repository. Paths must match exactly.
func NoApprovalRequired(e *env.Environment, files []github.PullRequestFile) bool {
	if len(files) == 0 || !slices.Contains(NoApprovalRequiredAuthors(e.Repository), e.Author) {
		return false
	}
	paths := NoApprovalRequiredPaths(e.Repository)
	for _, file := range files {
		if !slices.Contains(paths, file.Name) || (file.PreviousName != "" && !slices.Contains(paths, file.PreviousName)) {
			return false
		}
	}
	return true
}

func isAllowedRobot(author string) bool {
	switch author {
	case Dependabot, RenovateBotPrivate, RenovateBotPublic, PostReleaseBot:
		return true
	}
	return false
}

// Reviewer is a code reviewer.
type Reviewer struct {
	// Owner is true if the reviewer is a code or docs owner (required for all reviews).
	Owner bool `json:"owner"`
	// PreferredOnly is true if the reviewer should only be included in preferred reviewer paths.
	PreferredOnly bool `json:"preferredOnly,omitempty"`
	// PreferredReviewerFor contains a list of file paths that this reviewer
	// should be selected to review.
	PreferredReviewerFor []string `json:"preferredReviewerFor,omitempty"`
}

// Rand allows to override randon number generator in tests.
type Rand interface {
	Intn(int) int
}

// Config holds code reviewer configuration.
type Config struct {
	// Rand is a random number generator. It is not safe for cryptographic
	// operations.
	Rand Rand

	// CodeReviewersOmit is a map of code reviews and code reviewers to omit.
	CodeReviewersOmit map[string]bool `json:"codeReviewersOmit"`

	// RepoReviewers defines reviewers for repositories by repo slug.
	RepoReviewers map[string]map[string]Reviewer `json:"repoReviewers,omitempty"`

	// CoreReviewers and CloudReviewers define reviewers for repositories owned
	// by the core and cloud teams.
	CoreReviewers  map[string]Reviewer `json:"coreReviewers"`
	CloudReviewers map[string]Reviewer `json:"cloudReviewers"`

	// DocsReviewers and DocsReviewersOmit is a map of docs reviews and docs
	// reviewers to omit.
	DocsReviewers     map[string]Reviewer `json:"docsReviewers"`
	DocsReviewersOmit map[string]bool     `json:"docsReviewersOmit"`

	// ReleaseReviewers is a list of reviewers for release PRs.
	ReleaseReviewers []string `json:"releaseReviewers"`

	// Admins are assigned reviews when no others match.
	Admins []string `json:"admins"`
}

// CheckAndSetDefaults checks and sets defaults.
func (c *Config) CheckAndSetDefaults() error {
	if c.Rand == nil {
		// Reviewer selection only needs to be spread out, not unpredictable.
		c.Rand = rand.New(rand.NewSource(time.Now().UnixNano())) //nolint:gosec // not used for anything security sensitive
	}

	if c.CoreReviewers == nil {
		return trace.BadParameter("missing parameter CoreReviewers")
	}

	if c.CloudReviewers == nil {
		return trace.BadParameter("missing parameter CloudReviewers")
	}

	if c.CodeReviewersOmit == nil {
		return trace.BadParameter("missing parameter CodeReviewersOmit")
	}

	if c.DocsReviewers == nil {
		return trace.BadParameter("missing parameter DocsReviewers")
	}
	if c.DocsReviewersOmit == nil {
		return trace.BadParameter("missing parameter DocsReviewersOmit")
	}

	if c.Admins == nil {
		return trace.BadParameter("missing parameter Admins")
	}

	return nil
}

// Assignments can be used to assign and check code reviewers.
type Assignments struct {
	c *Config
}

// FromString parses JSON formatted configuration and returns assignments.
func FromString(reviewers string) (*Assignments, error) {
	if reviewers == EmptyReviewers {
		log.Printf("Generating assignments/reviewers from empty configuration.")
		return New(emptyConfig())
	}
	var c Config
	if err := json.Unmarshal([]byte(reviewers), &c); err != nil {
		return nil, trace.Wrap(err)
	}
	log.Printf("Reviewers loaded with %d repos, %d cloud, and %d core reviewers", len(c.RepoReviewers), len(c.CloudReviewers), len(c.CoreReviewers))

	r, err := New(&c)
	if err != nil {
		return nil, trace.Wrap(err)
	}

	return r, nil
}

// New returns new code review assignments.
func New(c *Config) (*Assignments, error) {
	if err := c.CheckAndSetDefaults(); err != nil {
		return nil, trace.Wrap(err)
	}

	return &Assignments{
		c: c,
	}, nil
}

// emptyConfig returns a struct initialized with empty maps and slices that can pass
// CheckAndSetDefaults()
func emptyConfig() *Config {
	c := Config{
		CodeReviewersOmit: map[string]bool{},
		RepoReviewers:     map[string]map[string]Reviewer{},
		CoreReviewers:     map[string]Reviewer{},
		CloudReviewers:    map[string]Reviewer{},
		DocsReviewers:     map[string]Reviewer{},
		DocsReviewersOmit: map[string]bool{},
		ReleaseReviewers:  []string{},
		Admins:            []string{},
	}
	return &c
}

// IsInternal checks whether the author of a PR is explicitly
// listed as an internal code or docs reviewer.
func (r *Assignments) IsInternal(author string) bool {
	if isAllowedRobot(author) {
		return true
	}

	_, core := r.c.CoreReviewers[author]
	_, cloud := r.c.CloudReviewers[author]
	_, docs := r.c.DocsReviewers[author]
	for _, reviewers := range r.c.RepoReviewers {
		if _, ok := reviewers[author]; ok {
			return true
		}
	}
	return core || cloud || docs
}

// Get will return a list of code reviewers for a given author.
func (r *Assignments) Get(e *env.Environment, changes env.Changes, files []github.PullRequestFile) []string {
	if !changes.Large && !changes.Release && NoApprovalRequired(e, files) {
		return nil
	}
	var reviewers []string

	// TODO: consider existing review assignments here
	// https://github.com/gravitational/teleport/issues/10420

	switch {
	case changes.Code:
		// Docs reviews are not requested when code changes, but their reviews
		// still count. PRs that change code and docs are usually minor docs
		// updates that a developer can verify.
		log.Printf("Assign: Found code changes (docs changes: %v).", changes.Docs)
		reviewers = append(reviewers, r.getCodeReviewers(e, files, false)...)
	case changes.Docs:
		log.Printf("Assign: Found docs changes.")
		reviewers = append(reviewers, r.getCodeReviewers(e, files, true)...)
	// Strange state, an empty commit? Return admin reviewers.
	case !changes.Docs && !changes.Code:
		log.Printf("Assign: Found no docs or code changes.")
		reviewers = append(reviewers, r.getAdminReviewers(e.Author)...)
	}

	return reviewers
}

func (r *Assignments) repoReviewers(e *env.Environment) map[string]Reviewer {
	// RFDs are shared by core and cloud, so use the author's reviewer pools.
	if e.Repository == env.RFDRepo {
		return r.rfdRepoReviewers(e)
	}
	if reviewers, ok := r.c.RepoReviewers[e.Repository]; ok {
		return reviewers
	}

	switch e.RepoOwnerTeam() {
	case env.CloudTeam:
		return r.c.CloudReviewers
	case env.CoreTeam:
		return r.c.CoreReviewers
	}
	return map[string]Reviewer{}
}

func (r *Assignments) rfdRepoReviewers(e *env.Environment) map[string]Reviewer {
	_, core := r.c.CoreReviewers[e.Author]
	_, cloud := r.c.CloudReviewers[e.Author]
	reviewers := make(map[string]Reviewer)
	switch {
	case core && cloud:
		// A reviewer who is an owner in either pool remains an owner.
		addRFDReviewers(reviewers, r.c.CoreReviewers)
		addRFDReviewers(reviewers, r.c.CloudReviewers)
	case core:
		addRFDReviewers(reviewers, r.c.CoreReviewers)
	case cloud:
		addRFDReviewers(reviewers, r.c.CloudReviewers)
	default:
		return nil
	}
	return reviewers
}

func (r *Assignments) isRFDReviewer(author string) bool {
	_, core := r.c.CoreReviewers[author]
	_, cloud := r.c.CloudReviewers[author]
	return core || cloud
}

// addRFDReviewers ignores preferences tied to paths in the core and cloud repos.
func addRFDReviewers(dst, src map[string]Reviewer) {
	for name, reviewer := range src {
		if reviewer.PreferredOnly {
			continue
		}
		reviewer.Owner = reviewer.Owner || dst[name].Owner
		reviewer.PreferredReviewerFor = nil
		dst[name] = reviewer
	}
}

func (r *Assignments) getReleaseReviewers() []string {
	return r.c.ReleaseReviewers
}

func (r *Assignments) getDocsReviewers(e *env.Environment, files []github.PullRequestFile) []string {
	// See if any code reviewers are designated preferred reviewers for one of
	// the changed docs files. If so, add them as docs reviewers.
	repoReviewers := r.repoReviewers(e)
	a, b := getReviewerSets(e.Author, repoReviewers, r.c.CodeReviewersOmit)
	preferredCodeReviewers := r.getAllPreferredReviewers(repoReviewers, append(a, b...), files)

	// Get the docs reviewer pool, which does not depend on the files
	// changed by a pull request.
	docsA, docsB := getReviewerSets(e.Author, r.c.DocsReviewers, r.c.DocsReviewersOmit)
	reviewers := append(preferredCodeReviewers, append(docsA, docsB...)...)

	// If no docs reviewers were assigned, assign admin reviews.
	if len(reviewers) == 0 {
		log.Println("No docs reviewers found. Assigning admin reviewers.")
		return r.getAdminReviewers(e.Author)
	}
	return reviewers
}

func (r *Assignments) getCodeReviewers(e *env.Environment, files []github.PullRequestFile, docsOnly bool) []string {
	reviewers := r.repoReviewers(e)

	// Obtain full sets of reviewers.
	setA, setB := r.codeReviewerSets(e, reviewers)
	if e.Repository == env.RFDRepo && (len(setA) == 0 || len(setB) == 0) {
		log.Printf("Assign: RFD reviewer pool has an empty group; assigning admins.")
		return r.getAdminReviewers(e.Author)
	}

	// Sort the sets to get predictable order. It doesn't matter in real use
	// because selection is randomized but helps in tests.
	sort.Strings(setA)
	sort.Strings(setB)

	// Pick the preferred reviewer covering the most changed files, otherwise
	// pick at random from reviewers whose preferredOnly field is false.
	pick := func(set []string) string {
		if preferred := rankByCoverage(reviewers, r.getPreferredReviewers(reviewers, set, files), files); len(preferred) > 0 {
			return preferred[0]
		}
		set = filterPreferredOnly(reviewers, set, false)
		return set[r.c.Rand.Intn(len(set))]
	}

	a := pick(setA)
	if docsOnly {
		if d := r.pickDocsReviewer(e, a); d != "" {
			return []string{a, d}
		}
		log.Println("Assign: No docs reviewers found, assigning a code reviewer instead.")
	}
	return []string{a, pick(setB)}
}

// pickDocsReviewer returns a random docs reviewer other than the author and
// exclude, or an empty string if there are none.
func (r *Assignments) pickDocsReviewer(e *env.Environment, exclude string) string {
	docsA, docsB := getReviewerSets(e.Author, r.c.DocsReviewers, r.c.DocsReviewersOmit)
	var docs []string
	for _, d := range append(docsA, docsB...) {
		if d != exclude {
			docs = append(docs, d)
		}
	}
	if len(docs) == 0 {
		return ""
	}
	return docs[r.c.Rand.Intn(len(docs))]
}

// rankByCoverage sorts names by the number of files each reviewer is a
// preferred reviewer for (descending), breaking ties by name.
func rankByCoverage(reviewers map[string]Reviewer, names []string, files []github.PullRequestFile) []string {
	coverage := make(map[string]int, len(names))
	for _, name := range names {
		coverage[name] = preferredCoverage(reviewers[name], files)
	}
	sort.SliceStable(names, func(i, j int) bool {
		if coverage[names[i]] != coverage[names[j]] {
			return coverage[names[i]] > coverage[names[j]]
		}
		return names[i] < names[j]
	})
	return names
}

// preferredCoverage returns the number of files the reviewer is a preferred
// reviewer for, respecting exclusions.
func preferredCoverage(reviewer Reviewer, files []github.PullRequestFile) int {
	var n int
	for _, file := range files {
		matched, excluded := false, false
		for _, p := range reviewer.PreferredReviewerFor {
			switch {
			case p == "":
			case p[0] == '!':
				excluded = excluded || strings.HasPrefix(file.Name, p[1:])
			default:
				matched = matched || strings.HasPrefix(file.Name, p)
			}
		}
		if matched && !excluded {
			n++
		}
	}
	return n
}

// getPreferredReviewers returns a list of reviewers that would be preferrable
// to review the provided changeset. Returns at most one preferred reviewer per
// file path.
func (r *Assignments) getPreferredReviewers(teamReviewers map[string]Reviewer, set []string, files []github.PullRequestFile) (preferredReviewers []string) {
	// To avoid assigning too many reviewers iterate over paths that we have
	// preferred reviewers for and see if any of them are among the changeset.
	coveredPaths := make(map[string]struct{})
	index := r.indexPreferredReviewersMap(teamReviewers, set)
	for path, reviewers := range index.pathToReviewers {
		if _, ok := coveredPaths[path]; ok {
			continue
		}
		for _, file := range files {
			if strings.HasPrefix(file.Name, path) {
				// Before marking that the preferred path is covered,
				// we need to check if the reviewer has a rule that excludes the file.
				potentialReviewers := make([]string, 0, len(reviewers))
				for _, reviewer := range reviewers {
					if !index.reviewerExcludesPath(reviewer, file.Name) {
						potentialReviewers = append(potentialReviewers, reviewer)
					}
				}

				if len(potentialReviewers) == 0 {
					continue
				}

				reviewer := potentialReviewers[r.c.Rand.Intn(len(potentialReviewers))]
				log.Printf("Picking %v as preferred reviewer for %v which matches %v.", reviewer, file.Name, path)
				preferredReviewers = append(preferredReviewers, reviewer)
				for _, path := range teamReviewers[reviewer].PreferredReviewerFor {
					coveredPaths[path] = struct{}{}
				}
				break
			}
		}
	}
	return preferredReviewers
}

// getAllPreferredReviewers returns a list of reviewers that would be
// preferrable to review the provided changeset. Includes 1 preferred
// reviewer for each file path in the changeset.
func (r *Assignments) getAllPreferredReviewers(reviewers map[string]Reviewer, set []string, files []github.PullRequestFile) (preferredReviewers []string) {
	// Check each key in the preferred reviewer map, which is a file path
	// that reviewers are assigned to. For any file names in the changeset
	// that begin with that file path, add the reviewers for that pile path
	// to the set of preferred reviewers. Look up each reviewer in a map to
	// avoid duplication.
	assigned := make(map[string]struct{})
	index := r.indexPreferredReviewersMap(reviewers, set)
	for path, reviewers := range index.pathToReviewers {
		for _, file := range files {
			if !strings.HasPrefix(file.Name, path) {
				continue
			}
			for _, rev := range reviewers {
				if _, ok := assigned[rev]; ok {
					continue
				}

				if !index.reviewerExcludesPath(rev, file.Name) {
					assigned[rev] = struct{}{}
					preferredReviewers = append(preferredReviewers, rev)
				}
			}
		}
	}
	return preferredReviewers
}

type preferredReviewersIndex struct {
	pathToReviewers         map[string][]string
	reviewersToExcludedPath map[string][]string
}

func (i preferredReviewersIndex) reviewerExcludesPath(reviewer, path string) bool {
	for _, excludedPath := range i.reviewersToExcludedPath[reviewer] {
		if strings.HasPrefix(path, excludedPath) {
			return true
		}
	}
	return false
}

// indexPreferredReviewersMap builds an index of preferred reviewers for file paths, and of excluded file paths for reviewers.
func (r *Assignments) indexPreferredReviewersMap(reviewers map[string]Reviewer, set []string) preferredReviewersIndex {
	index := preferredReviewersIndex{
		pathToReviewers:         make(map[string][]string),
		reviewersToExcludedPath: make(map[string][]string),
	}
	for _, name := range set {
		if reviewer, ok := reviewers[name]; ok {
			for _, path := range reviewer.PreferredReviewerFor {
				if len(path) == 0 {
					continue
				}
				if path[0] == '!' {
					index.reviewersToExcludedPath[name] = append(index.reviewersToExcludedPath[name], path[1:])
				} else {
					index.pathToReviewers[path] = append(index.pathToReviewers[path], name)
				}
			}
		}
	}
	return index
}

// getAdminReviewers returns the list of admin reviewers. Respects code
// reviewer omits and removes admins in omit list from reviews.
func (r *Assignments) getAdminReviewers(author string) []string {
	var reviewers []string
	for _, v := range r.c.Admins {
		if v == author {
			continue
		}
		if _, ok := r.c.CodeReviewersOmit[v]; ok {
			continue
		}
		reviewers = append(reviewers, v)
	}
	return reviewers
}

func (r *Assignments) getCodeReviewerSets(e *env.Environment) ([]string, []string) {
	return r.codeReviewerSets(e, r.repoReviewers(e))
}

func (r *Assignments) codeReviewerSets(e *env.Environment, reviewers map[string]Reviewer) ([]string, []string) {
	// Internal non-Core contributors get assigned from the admin reviewer set.
	// Admins will review, triage, and re-assign.
	if !r.IsInternal(e.Author) || (e.Repository == env.RFDRepo && reviewers == nil) {
		admins := r.getAdminReviewers(e.Author)
		n := len(admins) / 2
		return admins[:n], admins[n:]
	}
	return getReviewerSets(e.Author, reviewers, r.c.CodeReviewersOmit)
}

// CheckExternal requires two admins have approved.
func (r *Assignments) CheckExternal(author string, reviews []github.Review) error {
	log.Printf("Check: Found external author %q.", author)

	reviewers := r.GetAdminCheckers(author)

	if checkN(reviewers, reviews) > 1 {
		return nil
	}
	return trace.BadParameter("at least two approvals required from %v", reviewers)
}

// CheckInternal will verify if required reviewers have approved. Checks if
// docs and if each set of code reviews have approved. Admin approvals bypass
// all checks.
func (r *Assignments) CheckInternal(e *env.Environment, reviews []github.Review, changes env.Changes, files []github.PullRequestFile) error {
	log.Printf("Check: Found internal author %v.", e.Author)
	if e.Repository == env.RFDRepo && !r.isRFDReviewer(e.Author) {
		return r.CheckExternal(e.Author, reviews)
	}

	// Skip checks if admins have approved.
	if check(r.GetAdminCheckers(e.Author), reviews) {
		log.Println("Check: Detected admin approval, skipping the rest of checks.")
		return nil
	}

	if changes.Code && changes.Large {
		log.Println("Check: Detected large PR, requiring admin approval")
		if !check(r.GetAdminCheckers(e.Author), reviews) {
			return trace.BadParameter("this PR is large and requires admin approval to merge")
		}
	}

	if changes.Release {
		log.Println("Check: Detected release PR.")
		if err := r.checkInternalReleaseReviews(reviews); err != nil {
			return trace.Wrap(err)
		}
		return nil
	}

	if NoApprovalRequired(e, files) {
		log.Println("Check: Beam dependency bot PR requires no approvals.")
		return nil
	}

	// Strange state, an empty commit? Check admins.
	if !changes.Docs && !changes.Code {
		log.Printf("Check: Found no docs or code changes, requiring admin approvals")
		if checkN(r.GetAdminCheckers(e.Author), reviews) < 2 {
			return trace.BadParameter("requires two admin approvals")
		}
	}

	return trace.Wrap(r.checkInternalReviews(e, changes, reviews, files))
}

func (r *Assignments) checkInternalReleaseReviews(reviews []github.Review) error {
	reviewers := r.getReleaseReviewers()
	if len(reviewers) == 0 {
		return trace.BadParameter("list of release reviewers is empty, check releaseReviewers field in the reviewers map")
	}

	if check(reviewers, reviews) {
		return nil
	}

	return trace.BadParameter("requires at least one approval from %v", reviewers)
}

// checkInternalReviews checks whether review requirements are satisfied
// for a PR authored by an internal employee
func (r *Assignments) checkInternalReviews(e *env.Environment, changes env.Changes, reviews []github.Review, files []github.PullRequestFile) error {
	setA, setB := getReviewerSets(e.Author, r.repoReviewers(e), map[string]bool{})

	// If this PR touches docs, then approvals from docs reviewers also count.
	// Add them to set B, as docs reviewers are not required so long as we get
	// the appropriate number of approvals.
	if changes.Docs {
		log.Printf("Check: PR contains docs changes, adding docs reviewers to group 2")
		setB = append(setB, r.getDocsReviewers(e, files)...)
	}

	// PRs can be approved if you either have multiple code owners that approve
	// or code owner and code reviewer. An exception is for PRs that
	// only modify paths that require a single approver.
	a := checkN(setA, reviews)
	b := checkN(setB, reviews)
	switch {
	case changes.ApproverCount == 1 && (a >= 1 || b >= 1):
		return nil
	case a >= changes.ApproverCount:
		return nil
	case a > 0 && b > 0 && a+b >= changes.ApproverCount:
		return nil
	}

	if b > 0 && a == 0 {
		return trace.BadParameter("missing approver from g1 set: %v", setA)
	}

	if a > 0 && b == 0 {
		return trace.BadParameter("missing approver from g2 set: %v", setB)
	}

	return trace.BadParameter("at least one approval required from each set %v %v", setA, setB)
}

// GetAdminCheckers returns list of admins approvers.
func (r *Assignments) GetAdminCheckers(author string) []string {
	var reviewers []string
	for _, v := range r.c.Admins {
		if v == author {
			continue
		}
		reviewers = append(reviewers, v)
	}
	return reviewers
}

func getReviewerSets(author string, reviewers map[string]Reviewer, reviewersOmit map[string]bool) ([]string, []string) {
	var setA []string
	var setB []string

	for k, v := range reviewers {
		// Skip over reviewers that are marked as omit.
		if _, ok := reviewersOmit[k]; ok {
			continue
		}
		// Skip author, can't assign/review own PR.
		if k == author {
			continue
		}

		if v.Owner {
			setA = append(setA, k)
		} else {
			setB = append(setB, k)
		}
	}

	return setA, setB
}

func check(reviewers []string, reviews []github.Review) bool {
	return checkN(reviewers, reviews) > 0
}

func checkN(reviewers []string, reviews []github.Review) int {
	r := reviewsByAuthor(reviews)

	var n int
	for _, reviewer := range reviewers {
		if state, ok := r[reviewer]; ok && state == Approved {
			n++
		}
	}
	return n
}

func reviewsByAuthor(reviews []github.Review) map[string]string {
	m := map[string]string{}

	for _, review := range reviews {
		// Always pick up the last submitted review from each reviewer.
		if state, ok := m[review.Author]; ok {
			// If the reviewer left comments after approval, skip this review.
			if review.State == Commented && state == Approved {
				continue
			}
		}
		m[review.Author] = review.State
	}

	return m
}

// filterPreferredOnly returns all names in set whose preferredOnly field is set to the preferredOnly parameter.
func filterPreferredOnly(reviewers map[string]Reviewer, set []string, preferredOnly bool) []string {
	filtered := make([]string, 0, len(set))
	for _, name := range set {
		reviewer, ok := reviewers[name]
		if !ok {
			// set may only contain admin users that aren't also included in reviewers
			filtered = append(filtered, name)
			continue
		}
		if reviewer.PreferredOnly == preferredOnly {
			filtered = append(filtered, name)
		}
	}
	return filtered
}

const (
	// Commented is a code review where the reviewer has left comments only.
	Commented = "COMMENTED"
	// Approved is a code review where the reviewer has approved changes.
	Approved = "APPROVED"
	// ChangesRequested is a code review where the reviewer has requested changes.
	ChangesRequested = "CHANGES_REQUESTED"
)
