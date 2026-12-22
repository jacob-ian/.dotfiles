package pr

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"jmux/internal/cachefile"
	"jmux/internal/ghctl"
	"jmux/internal/gitctl"
	"jmux/internal/notify"
	"jmux/internal/repo"
)

const cacheTTL = 5 * time.Minute

const cacheFile = "prs.json"

// orgEnv is a comma-separated org allowlist; unset means all orgs.
const orgEnv = "JMUX_PR_ORGS"

func allowedOrgs() []string {
	raw := strings.TrimSpace(os.Getenv(orgEnv))
	if raw == "" {
		return nil
	}
	var orgs []string
	for o := range strings.SplitSeq(raw, ",") {
		if o = strings.TrimSpace(o); o != "" {
			orgs = append(orgs, o)
		}
	}
	return orgs
}

type prCache struct {
	FetchedAt time.Time            `json:"fetched_at"`
	Results   []ghctl.SearchResult `json:"results"`
}

func readCache() (results []ghctl.SearchResult, age time.Duration, ok bool) {
	var c prCache
	if !cachefile.Read(cacheFile, &c) {
		return nil, 0, false
	}
	return c.Results, time.Since(c.FetchedAt), true
}

func loadResults(refresh bool) ([]ghctl.SearchResult, error) {
	if !refresh {
		if results, age, ok := readCache(); ok && age < cacheTTL {
			return results, nil
		}
	}
	results, err := ghctl.SearchMyPRs(allowedOrgs())
	if err != nil {
		return nil, err
	}
	cachefile.Write(cacheFile, prCache{FetchedAt: time.Now(), Results: results})
	return results, nil
}

// formatRows renders the picker rows: mine in green, and dim where local is
// non-nil and lacks the repo, since picking it can't open a review.
func formatRows(results []ghctl.SearchResult, local map[string]bool) []string {
	items := make([]string, len(results))
	for i, r := range results {
		items[i] = formatItemsRow(rowMarker(r.Author.Login), r.Repository.NameWithOwner, r.Number, r.IsDraft, r.Title, byline(r.Author.Login, r.Owner), r.HeadRefName, r.BaseRefName)
		var sgr []string
		if local != nil && !local[strings.ToLower(r.Repository.NameWithOwner)] {
			sgr = append(sgr, "2")
		}
		if r.Mine {
			sgr = append(sgr, "32")
		}
		if len(sgr) > 0 {
			display, hidden, _ := strings.Cut(items[i], "\t")
			items[i] = "\x1b[" + strings.Join(sgr, ";") + "m" + display + "\x1b[0m\t" + hidden
		}
	}
	return items
}

// localSlugs is the lowercased "owner/repo" of every bare clone's origin.
func localSlugs(cfg repo.Config) map[string]bool {
	bares := cfg.BareRepos()
	slugs := make([]string, len(bares))
	var wg sync.WaitGroup
	for i, bare := range bares {
		wg.Go(func() { slugs[i] = gitctl.RepoSlug(bare) })
	}
	wg.Wait()
	local := make(map[string]bool, len(slugs))
	for _, s := range slugs {
		if s != "" {
			local[strings.ToLower(s)] = true
		}
	}
	return local
}

// RunItems handles `jmux fzf pr items [--refresh|--repo <slug>]`, printing the
// picker rows for fzf's reload bindings. A failed refresh keeps the cached rows
// so the picker doesn't clear.
func RunItems(cfg repo.Config, args []string) {
	if len(args) >= 2 && args[0] == "--repo" {
		if err := printRepoItems(args[1]); err != nil {
			notify.Errorf("list PRs: %s", gitctl.CleanErr(err))
		}
		return
	}
	refresh := len(args) > 0 && args[0] == "--refresh"
	results, err := loadResults(refresh)
	if err != nil {
		if cached, _, ok := readCache(); ok {
			results = cached
		}
		notify.Errorf("refresh PRs: %s", gitctl.CleanErr(err))
	}
	for _, row := range formatRows(results, localSlugs(cfg)) {
		fmt.Println(row)
	}
}

func printRepoItems(slug string) error {
	prs, err := ghctl.ListPRs(slug)
	if err != nil {
		return err
	}
	for _, row := range formatRows(prs, nil) {
		fmt.Println(row)
	}
	return nil
}
