//go:build e2e

package e2e

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func ensureAutomergeBranch(t *testing.T, gc *giteaClient, repo, branch, from string) {
	t.Helper()
	exists, err := gc.branchExists(repo, branch)
	if err != nil {
		t.Fatalf("check branch %s: %v", branch, err)
	}
	if !exists {
		if err := gc.createBranch(repo, branch, from); err != nil {
			t.Fatalf("create branch %s: %v", branch, err)
		}
	}
}

func waitForAdminPage(t *testing.T, client *adminWebClient, path string, timeout time.Duration, desc string, pred func(string) bool) string {
	t.Helper()
	var body string
	err := waitFor(timeout, desc, func() (bool, error) {
		code, b, err := client.get(path)
		if err != nil {
			return false, err
		}
		if code != http.StatusOK {
			return false, fmt.Errorf("status %d", code)
		}
		body = b
		return pred(b), nil
	})
	if err != nil {
		t.Fatalf("%s: %v (last body prefix: %s)", desc, err, truncateForError([]byte(body)))
	}
	return body
}

func loginAdmin(t *testing.T, env e2eEnv) (*adminWebClient, string) {
	t.Helper()
	client := newAdminWebClient(env)
	code, body, err := client.postForm("/login", url.Values{"username": {env.AdminUser}, "password": {env.AdminPassword}})
	if err != nil || code != http.StatusOK {
		t.Fatalf("admin login: code=%d err=%v", code, err)
	}
	csrf := htmlInputValue(body, "_csrf")
	if csrf == "" {
		t.Fatal("admin login did not return csrf")
	}
	return client, csrf
}

func dockerExec(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("docker", append([]string{"exec", "e2e-webhook-service"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestE2E_AutomergeMirrorsSuccessMultiDestinationAndPersistence(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"automerge-success",
		"Bare-зеркала созданы до первого push и переживают перезапуск контейнера; push в rc сливается merge-коммитами в dev и staging, исходная ветка сохраняется.",
	)
	t.Cleanup(func() { sc.finish(t) })
	env := fx.env

	// Mirrors of repositories with enabled rules are ready before first push.
	admin, csrf := loginAdmin(t, env)
	mirrorsBody := waitForAdminPage(t, admin, "/automerge/mirrors", waitTimeout, "mirrors page lists initial mirrors", func(b string) bool {
		return strings.Contains(b, repoAutomerge) && strings.Contains(b, repoAutomergeConflict)
	})
	sc.check(t, "страница зеркал показывает репозитории с зеркалами", strings.Contains(mirrorsBody, repoAutomerge) && strings.Contains(mirrorsBody, repoAutomergeConflict), "org/repo mirrors listed", "listed")

	inodeBefore := dockerExec(t, "stat", "-c", "%i", "/var/lib/webhook/mirrors/e2e/automerge.git/HEAD")
	restart := exec.Command("docker", "compose", "restart", "webhook-service")
	restart.Dir = "."
	if out, err := restart.CombinedOutput(); err != nil {
		t.Fatalf("restart webhook-service: %v\n%s", err, out)
	}
	sc.requireNoError(t, "webhook-service перезапущен", waitHTTP(env.WebhookURL+"/health", webhookHealthTimeout))
	inodeAfter := dockerExec(t, "stat", "-c", "%i", "/var/lib/webhook/mirrors/e2e/automerge.git/HEAD")
	sc.check(t, "существующее зеркало переиспользовано после перезапуска", inodeBefore == inodeAfter, inodeBefore, inodeAfter)
	admin, csrf = loginAdmin(t, env)
	_ = csrf

	gc := fx.gitea
	ensureAutomergeBranch(t, gc, repoAutomerge, "dev", "main")
	ensureAutomergeBranch(t, gc, repoAutomerge, "staging", "main")
	ensureAutomergeBranch(t, gc, repoAutomerge, "rc", "main")
	// Advance destinations so fast-forward is possible; automerge must still create merge commits.
	if err := gc.createFile(repoAutomerge, "dev", fmt.Sprintf("base-dev-%s.txt", uniq), "dev\n", "chore: dev base"); err != nil {
		t.Fatalf("dev base: %v", err)
	}
	if err := gc.createFile(repoAutomerge, "staging", fmt.Sprintf("base-staging-%s.txt", uniq), "staging\n", "chore: staging base"); err != nil {
		t.Fatalf("staging base: %v", err)
	}
	devBefore, err := gc.branchSHA(repoAutomerge, "dev")
	if err != nil {
		t.Fatal(err)
	}
	stagingBefore, err := gc.branchSHA(repoAutomerge, "staging")
	if err != nil {
		t.Fatal(err)
	}
	fileName := fmt.Sprintf("automerge/success-%d.txt", time.Now().UnixNano())
	if err := gc.createFile(repoAutomerge, "rc", fileName, "success\n", "feat: automerge success "+uniq); err != nil {
		t.Fatalf("push to rc: %v", err)
	}
	rcSHA, err := gc.branchSHA(repoAutomerge, "rc")
	if err != nil {
		t.Fatal(err)
	}

	waitForCommit := func(branch, before string) commitInfo {
		var commit commitInfo
		err := waitFor(waitTimeout, "merge commit in "+branch, func() (bool, error) {
			c, err := gc.latestCommit(repoAutomerge, branch)
			if err != nil {
				return false, err
			}
			commit = c
			return c.SHA != before && len(c.Parents) == 2, nil
		})
		if err != nil {
			t.Fatalf("wait merge %s: %v", branch, err)
		}
		return commit
	}
	devCommit := waitForCommit("dev", devBefore)
	stagingCommit := waitForCommit("staging", stagingBefore)
	sc.check(t, "dev получил merge-коммит с двумя родителями", len(devCommit.Parents) == 2, "2 parents", fmt.Sprintf("%d", len(devCommit.Parents)))
	sc.check(t, "staging получил merge-коммит с двумя родителями", len(stagingCommit.Parents) == 2, "2 parents", fmt.Sprintf("%d", len(stagingCommit.Parents)))
	sc.check(t, "заголовок merge-коммита соответствует шаблону", strings.Contains(devCommit.Commit.Message, "Automerge rc -> dev"), "Automerge rc -> dev", devCommit.Commit.Message)
	rcAfter, err := gc.branchSHA(repoAutomerge, "rc")
	if err != nil {
		t.Fatal(err)
	}
	sc.check(t, "ветка-источник rc сохранена и не изменена", rcAfter == rcSHA, rcSHA, rcAfter)
	prs, err := gc.listPRs(repoAutomerge, "all")
	if err != nil {
		t.Fatal(err)
	}
	mergedDev, mergedStaging := false, false
	for _, pr := range prs {
		if pr.Head.Ref == "rc" && pr.Base.Ref == "dev" && pr.Merged {
			mergedDev = true
		}
		if pr.Head.Ref == "rc" && pr.Base.Ref == "staging" && pr.Merged {
			mergedStaging = true
		}
	}
	sc.check(t, "созданы и слиты PR rc -> dev и rc -> staging", mergedDev && mergedStaging, "оба PR merged", fmt.Sprintf("dev=%v staging=%v", mergedDev, mergedStaging))

	hist := waitForAdminPage(t, admin, "/automerge/history?repository="+url.QueryEscape(repoAutomerge), waitTimeout, "history has merged runs", func(b string) bool {
		return strings.Count(b, "merged") >= 2 && strings.Contains(b, "push")
	})
	sc.check(t, "история автомерджа содержит merged-записи push", strings.Count(hist, "merged") >= 2, ">=2 merged", fmt.Sprintf("count=%d", strings.Count(hist, "merged")))

	// Metrics expose automerge and mirror gauges.
	metricsReq, _ := http.NewRequest(http.MethodGet, env.WebhookURL+"/metrics", nil)
	metricsReq.Header.Set("Authorization", "Bearer "+env.MetricsToken)
	resp, err := http.DefaultClient.Do(metricsReq)
	sc.requireNoError(t, "GET /metrics", err)
	metricsBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	metricsText := string(metricsBody)
	for _, metric := range []string{"webhook_service_automerge_runs_total", "webhook_service_automerge_run_duration_seconds", "webhook_service_mirror_disk_usage_bytes"} {
		sc.check(t, "метрика "+metric+" присутствует", strings.Contains(metricsText, metric), metric, "presence checked")
	}
}

func TestE2E_AutomergeConflictDraftPRReuseAndManualResolution(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"automerge-conflict",
		"Конфликт создаёт ветку от destination без лишнего коммита и draft/WIP ПР-заготовку с инструкцией; повторный push переиспользует её; после ручного разрешения и merge следующий push даёт up_to_date.",
	)
	t.Cleanup(func() { sc.finish(t) })
	gc := fx.gitea
	repo := repoAutomergeConflict
	ensureAutomergeBranch(t, gc, repo, "dev", "main")
	sourceBranch := "feature/conflict-" + uniq
	ensureAutomergeBranch(t, gc, repo, sourceBranch, "main")

	conflictPath := fmt.Sprintf("conflict/resolution-%d.txt", time.Now().UnixNano())
	if err := gc.createFile(repo, "dev", conflictPath, "dev side\n", "feat: dev side change"); err != nil {
		t.Fatalf("create dev side file: %v", err)
	}
	devBefore, err := gc.branchSHA(repo, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if err := gc.createFile(repo, sourceBranch, conflictPath, "feature side\n", "feat: feature side change"); err != nil {
		t.Fatalf("create feature side file: %v", err)
	}
	featureAfterFirst, err := gc.branchSHA(repo, sourceBranch)
	if err != nil {
		t.Fatal(err)
	}

	conflictBranch := "automerge/" + sourceBranch + "-to-dev"
	var draftPR prResponse
	err = waitFor(waitTimeout, "draft conflict PR", func() (bool, error) {
		prs, err := gc.listPRs(repo, "open")
		if err != nil {
			return false, err
		}
		for _, pr := range prs {
			if pr.Head.Ref == conflictBranch && pr.Base.Ref == "dev" && strings.HasPrefix(pr.Title, "WIP:") {
				draftPR = pr
				return true, nil
			}
		}
		return false, nil
	})
	sc.requireNoError(t, "создан draft/WIP ПР-заготовка", err)
	sc.check(t, "ПР-заготовка в статусе draft", draftPR.Draft, "draft=true", fmt.Sprintf("draft=%v title=%q", draftPR.Draft, draftPR.Title))
	for _, needle := range []string{conflictBranch, sourceBranch, "git checkout " + conflictBranch, "git merge origin/" + sourceBranch, "git push origin " + conflictBranch, "WIP", "dev"} {
		sc.check(t, "тело ПР-заготовки содержит "+needle, strings.Contains(draftPR.Body, needle), needle, "содержимое проверено")
	}
	conflictSHA, err := gc.branchSHA(repo, conflictBranch)
	if err != nil {
		t.Fatal(err)
	}
	sc.check(t, "ветка разрешения конфликта создана от destination без дополнительного коммита", conflictSHA == devBefore, devBefore, conflictSHA)
	devAfterConflict, err := gc.branchSHA(repo, "dev")
	if err != nil {
		t.Fatal(err)
	}
	sc.check(t, "ветка-назначение не изменена при конфликте", devAfterConflict == devBefore, devBefore, devAfterConflict)

	// Repeat push to source: reuse existing draft PR and branch without changes.
	if err := gc.createFile(repo, sourceBranch, fmt.Sprintf("automerge/extra-%d.txt", time.Now().UnixNano()), "extra\n", "feat: repeat conflict push"); err != nil {
		t.Fatalf("repeat push: %v", err)
	}
	admin, csrf := loginAdmin(t, fx.env)
	_ = csrf
	waitForAdminPage(t, admin, "/automerge/history?repository="+url.QueryEscape(repo)+"&outcome=conflict_pr_reused", waitTimeout, "history conflict_pr_reused", func(b string) bool {
		return strings.Contains(b, "conflict_pr_reused")
	})
	conflictSHA2, _ := gc.branchSHA(repo, conflictBranch)
	sc.check(t, "повторный push не изменяет ветку разрешения конфликта", conflictSHA2 == conflictSHA, conflictSHA, conflictSHA2)
	prsAfterRepeat, err := gc.listPRs(repo, "open")
	if err != nil {
		t.Fatal(err)
	}
	openConflictPRs := 0
	for _, pr := range prsAfterRepeat {
		if pr.Head.Ref == conflictBranch && pr.Base.Ref == "dev" {
			openConflictPRs++
		}
	}
	sc.check(t, "повторный push не создаёт второй ПР-заготовки", openConflictPRs == 1, "1", fmt.Sprintf("%d", openConflictPRs))

	// Manual resolution in a local clone: merge source into conflict branch, resolve, push.
	cloneDir := t.TempDir()
	repoURL := fmt.Sprintf("http://%s:%s@localhost:3000/%s.git", fx.env.GiteaUser, fx.env.GiteaPassword, repo)
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = cloneDir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=E2E", "GIT_AUTHOR_EMAIL=e2e@example.com",
			"GIT_COMMITTER_NAME=E2E", "GIT_COMMITTER_EMAIL=e2e@example.com",
			"GIT_TERMINAL_PROMPT=0",
		)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := git("clone", "-q", "-b", conflictBranch, repoURL, "."); err != nil {
		t.Fatalf("git clone: %v\n%s", err, out)
	}
	if out, err := git("config", "user.name", "E2E"); err != nil {
		t.Fatalf("git config name: %v %s", err, out)
	}
	if out, err := git("config", "user.email", "e2e@example.com"); err != nil {
		t.Fatalf("git config email: %v %s", err, out)
	}
	out, mergeErr := git("merge", "origin/"+sourceBranch)
	sc.check(t, "локальный merge источника в ветку разрешения даёт конфликт", mergeErr != nil, "конфликт", fmt.Sprintf("err=%v", mergeErr))
	_ = out
	if err := os.MkdirAll(filepath.Dir(filepath.Join(cloneDir, conflictPath)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cloneDir, conflictPath), []byte("resolved by e2e\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := git("add", "-A"); err != nil {
		t.Fatalf("git add: %v %s", err, out)
	}
	if out, err := git("commit", "-q", "-m", "chore: resolve conflict "+uniq); err != nil {
		t.Fatalf("git commit: %v %s", err, out)
	}
	if out, err := git("push", "-q", "origin", conflictBranch); err != nil {
		t.Fatalf("git push conflict branch: %v\n%s", err, out)
	}
	// Remove WIP from PR title (Gitea removes draft) and merge PR manually.
	if err := gc.updatePRTitle(repo, draftPR.Number, "Automerge conflict resolved"); err != nil {
		t.Fatalf("update PR title: %v", err)
	}
	var mergePRErr error
	err = waitFor(waitTimeout, "manual merge conflict PR", func() (bool, error) {
		mergePRErr = gc.mergePR(repo, draftPR.Number)
		if mergePRErr == nil {
			return true, nil
		}
		if strings.Contains(mergePRErr.Error(), "Please try again later") {
			_, _ = gc.getPR(repo, draftPR.Number)
			return false, nil
		}
		return false, mergePRErr
	})
	if err != nil {
		t.Fatalf("manual merge PR: %v (last error: %v)", err, mergePRErr)
	}
	devAfterResolve, err := gc.branchSHA(repo, "dev")
	if err != nil {
		t.Fatal(err)
	}
	sc.check(t, "после ручного merge ветка dev обновилась", devAfterResolve != devBefore, "новый SHA dev", devAfterResolve)

	// Subsequent push event for feature/conflict (no new commits) -> up_to_date.
	payload := []byte(fmt.Sprintf(`{"ref":"refs/heads/%s","before":%q,"after":%q,"repository":{"id":1,"name":"automerge-conflict","full_name":%q,"html_url":""},"sender":{"id":1,"login":"e2e","full_name":"E2E"}}`, sourceBranch, featureAfterFirst, featureAfterFirst, repo))
	code, err := fx.sendSignedPushWebhook(t, payload)
	sc.requireNoError(t, "отправить push-вебхук после разрешения конфликта", err)
	sc.check(t, "push-вебхук принят", code == http.StatusAccepted, "202", fmt.Sprintf("%d", code))
	waitForAdminPage(t, admin, "/automerge/history?repository="+url.QueryEscape(repo)+"&outcome=up_to_date", waitTimeout, "history up_to_date after resolve", func(b string) bool {
		return strings.Contains(b, "up_to_date")
	})
	sc.check(t, "после ручного разрешения дальнейший push даёт up_to_date", true, "up_to_date в истории", "найдено")
}

func TestE2E_AutomergePanelRulesMirrorsManualAndPages(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"automerge-panel",
		"Страницы графа, истории и зеркал работают; включение правила в панели создаёт зеркало в фоне; ручной запуск создаёт запись истории; удаление зеркала сохраняет историю и пересоздаётся при следующей операции.",
	)
	t.Cleanup(func() { sc.finish(t) })
	env := fx.env
	admin, csrf := loginAdmin(t, env)

	gc := fx.gitea
	ensureAutomergeBranch(t, gc, repoAutomerge, "dev", "main")
	ensureAutomergeBranch(t, gc, repoAutomerge, "staging", "main")
	ensureAutomergeBranch(t, gc, repoAutomerge, "rc", "main")

	// Graph page.
	graph := waitForAdminPage(t, admin, "/automerge?repo="+url.QueryEscape(repoAutomerge), waitTimeout, "automerge graph page", func(b string) bool {
		return strings.Contains(b, "automerge-graph") && strings.Contains(b, "rc-to-targets")
	})
	sc.check(t, "граф содержит узлы и рёбра правил", strings.Contains(graph, "graph-node") && strings.Contains(graph, "rc") && strings.Contains(graph, "dev") && strings.Contains(graph, "staging"), "graph present", "present")
	sc.check(t, "страница графа не подключает внешние ресурсы",
		strings.Contains(graph, "<svg") && !strings.Contains(graph, `src="http`) && !strings.Contains(graph, `href="http`),
		"только inline SVG/HTML", "проверено")

	// Make repeated runs deterministic: ensure rule disabled and stale mirror removed.
	rulePage := waitForAdminPage(t, admin, "/automerge?repo="+url.QueryEscape(repoAutomergePanel), waitTimeout, "panel repo page", func(b string) bool {
		return strings.Contains(b, "panel-rc-to-dev")
	})
	if strings.Contains(rulePage, ">Отключить<") {
		baseHash := htmlInputValue(rulePage, "base_hash")
		if _, _, err := admin.postForm("/automerge/rules/toggle", url.Values{
			"_csrf": {csrf}, "base_hash": {baseHash}, "repo": {repoAutomergePanel}, "name": {"panel-rc-to-dev"},
		}); err != nil {
			t.Fatalf("disable panel rule before test: %v", err)
		}
	}
	// Remove stale mirror of panel repo if present from previous runs.
	_, _, _ = admin.postForm("/automerge/mirrors/delete", url.Values{"_csrf": {csrf}, "repo": {repoAutomergePanel}})
	mirrorsBefore := waitForAdminPage(t, admin, "/automerge/mirrors", waitTimeout, "mirrors page without panel mirror", func(b string) bool {
		return strings.Contains(b, repoAutomerge) && strings.Contains(b, repoAutomergeConflict) && !strings.Contains(b, "<strong>"+repoAutomergePanel+"</strong>")
	})
	sc.check(t, "у отключённого правила зеркало ещё не создано", !strings.Contains(mirrorsBefore, repoAutomergePanel), "нет зеркала panel", "проверено")

	// Enable rule via panel -> background mirror initialization.
	rulePage = waitForAdminPage(t, admin, "/automerge?repo="+url.QueryEscape(repoAutomergePanel), waitTimeout, "panel repo page", func(b string) bool {
		return strings.Contains(b, "panel-rc-to-dev")
	})
	baseHash := htmlInputValue(rulePage, "base_hash")
	if baseHash == "" {
		t.Fatalf("base_hash missing on panel page")
	}
	code, _, err := admin.postForm("/automerge/rules/toggle", url.Values{
		"_csrf": {csrf}, "base_hash": {baseHash}, "repo": {repoAutomergePanel}, "name": {"panel-rc-to-dev"},
	})
	sc.requireNoError(t, "включение правила автомерджа через панель", err)
	if code != http.StatusSeeOther && code != http.StatusOK {
		t.Fatalf("toggle status=%d", code)
	}
	waitForAdminPage(t, admin, "/automerge/mirrors", waitTimeout, "panel mirror created in background", func(b string) bool {
		return strings.Contains(b, "<strong>"+repoAutomergePanel+"</strong>")
	})
	sc.check(t, "после включения правила зеркало создано в фоне", true, repoAutomergePanel, "listed")

	// Manual run from panel creates history record.
	code, _, err = admin.postForm("/automerge/run", url.Values{
		"_csrf": {csrf}, "repo": {repoAutomerge}, "rule": {"rc-to-targets"},
	})
	sc.requireNoError(t, "ручной запуск правил автомерджа", err)
	if code != http.StatusSeeOther && code != http.StatusOK {
		t.Fatalf("manual run status=%d", code)
	}
	waitForAdminPage(t, admin, "/automerge/history?repository="+url.QueryEscape(repoAutomerge)+"&trigger_source=manual", waitTimeout, "manual run history record", func(b string) bool {
		return strings.Contains(b, "manual") && (strings.Contains(b, "up_to_date") || strings.Contains(b, "merged") || strings.Contains(b, "error"))
	})
	sc.check(t, "ручной запуск создаёт запись истории с trigger_source=manual", true, "manual record", "найдено")

	// History detail page works.
	histCode, histList, err := admin.get("/automerge/history?repository=" + url.QueryEscape(repoAutomerge))
	sc.requireNoError(t, "GET /automerge/history", err)
	if histCode != http.StatusOK {
		t.Fatalf("history status=%d", histCode)
	}
	detailURL := ""
	if m := regexp.MustCompile(`href="(/automerge/history/[0-9]+)"`).FindStringSubmatch(histList); len(m) > 1 {
		detailURL = m[1]
	}
	if detailURL == "" {
		t.Fatal("history detail link not found")
	}
	detailCode, detailBody, err := admin.get(detailURL)
	sc.requireNoError(t, "GET history detail", err)
	sc.check(t, "детальная страница истории открывается", detailCode == http.StatusOK && strings.Contains(detailBody, "Источник запуска"), "200 и детали", fmt.Sprintf("status=%d", detailCode))

	// Delete mirror; history remains; next operation recreates mirror.
	code, _, err = admin.postForm("/automerge/mirrors/delete", url.Values{"_csrf": {csrf}, "repo": {repoAutomerge}})
	sc.requireNoError(t, "удаление зеркала через панель", err)
	if code != http.StatusSeeOther && code != http.StatusOK {
		t.Fatalf("mirror delete status=%d", code)
	}
	waitForAdminPage(t, admin, "/automerge/mirrors", waitTimeout, "mirror removed", func(b string) bool {
		return !strings.Contains(b, "<strong>"+repoAutomerge+"</strong>")
	})
	histAfterDelete := waitForAdminPage(t, admin, "/automerge/history?repository="+url.QueryEscape(repoAutomerge), waitTimeout, "history remains after mirror delete", func(b string) bool {
		return strings.Contains(b, "up_to_date") || strings.Contains(b, "merged")
	})
	sc.check(t, "удаление зеркала не удаляет историю", len(histAfterDelete) > 0, "история доступна", "проверено")

	code, _, err = admin.postForm("/automerge/run", url.Values{
		"_csrf": {csrf}, "repo": {repoAutomerge}, "rule": {"rc-to-targets"},
	})
	sc.requireNoError(t, "повторный ручной запуск после удаления зеркала", err)
	if code != http.StatusSeeOther && code != http.StatusOK {
		t.Fatalf("manual run after delete status=%d", code)
	}
	waitForAdminPage(t, admin, "/automerge/mirrors", waitTimeout, "mirror recreated by next automerge operation", func(b string) bool {
		return strings.Contains(b, repoAutomerge)
	})
	sc.check(t, "следующая операция автомерджа пересоздаёт удалённое зеркало", true, "зеркало восстановлено", "listed")
}

func TestE2E_AutomergePagesRequireAuthAndCSRF(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"automerge-panel-auth",
		"Страницы и действия автомерджа требуют аутентификацию, ручной запуск и очистка зеркал требуют CSRF; сообщение об отсутствии применимых правил отображается без постановки задачи.",
	)
	t.Cleanup(func() { sc.finish(t) })
	env := fx.env
	anon := newAdminWebClient(env)
	anon.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	code, _, err := anon.get("/automerge")
	sc.requireNoError(t, "GET /automerge без входа", err)
	// unauthorized GET redirects to /login
	sc.check(t, "страница автомерджа недоступна без входа", code == http.StatusSeeOther || code == http.StatusUnauthorized, "redirect/303", fmt.Sprintf("%d", code))
	code, _, err = anon.postForm("/automerge/run", url.Values{"repo": {repoAutomerge}})
	sc.requireNoError(t, "POST /automerge/run без входа", err)
	sc.check(t, "ручной запуск без входа отклоняется", code == http.StatusUnauthorized, "401", fmt.Sprintf("%d", code))

	admin, csrf := loginAdmin(t, env)
	code, _, err = admin.postForm("/automerge/run", url.Values{"repo": {repoAutomerge}, "rule": {"rc-to-targets"}})
	sc.requireNoError(t, "POST /automerge/run без CSRF", err)
	sc.check(t, "ручной запуск без CSRF отклоняется", code == http.StatusForbidden, "403", fmt.Sprintf("%d", code))
	// Use a separate cookie jar with disabled redirects to observe the 303 response.
	jarClient := newAdminWebClient(env)
	jarClient.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	code, _, err = jarClient.postForm("/login", url.Values{"username": {env.AdminUser}, "password": {env.AdminPassword}})
	sc.requireNoError(t, "login no-redirect", err)
	if code != http.StatusSeeOther {
		t.Fatalf("login redirect status=%d", code)
	}
	pageCode, pageBody, err := jarClient.get("/")
	sc.requireNoError(t, "GET / with jarClient", err)
	if pageCode != http.StatusOK {
		t.Fatalf("config page status=%d", pageCode)
	}
	jarCSRF := htmlInputValue(pageBody, "_csrf")
	if jarCSRF == "" {
		t.Fatal("jarClient csrf missing")
	}
	code, _, err = jarClient.postForm("/automerge/run", url.Values{
		"_csrf": {jarCSRF}, "repo": {repoAutomerge}, "rule": {"nonexistent"},
	})
	sc.requireNoError(t, "POST run nonexistent rule", err)
	sc.check(t, "для отсутствующего правила ручной запуск не ставится (редирект без запуска)", code == http.StatusSeeOther, "303", fmt.Sprintf("code=%d", code))
	// Verify via normal client that page shows flash message.
	_, body, err := admin.postForm("/automerge/run", url.Values{
		"_csrf": {csrf}, "repo": {repoAutomerge}, "rule": {"nonexistent"},
	})
	sc.requireNoError(t, "POST run nonexistent rule follow redirect", err)
	sc.check(t, "страница сообщает об отсутствии применимых правил", strings.Contains(body, "Применимых правил нет"), "Применимых правил нет", truncateForError([]byte(body)))
}
