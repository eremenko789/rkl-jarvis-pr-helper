//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestE2E_AllChecksPassAndJenkinsJob проверяет успешный сценарий:
// безопасный файл + валидный Conventional Commit, обе проверки публикуют success,
// появившаяся позже джоба Jenkins находится опросом и комментируется в PR.
func TestE2E_AllChecksPassAndJenkinsJob(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"all-checks-pass-jenkins",
		"PR с безопасным файлом и валидным коммитом: file_blacklist и conventional_commits успешны, Jenkins находит джобу, публикует комментарий и сборка проходит.",
	)
	t.Cleanup(func() { sc.finish(t) })

	branch := "e2e/valid-" + uniq
	filePath := "docs/safe-" + uniq + ".md"
	commitMessage := "feat: add safe documentation " + uniq
	pr := fx.openPR(t, sc, repoDemo, branch, filePath, "safe content", commitMessage, "E2E valid PR "+uniq)

	sc.sc.GiteaURL = fx.giteaPRURL(repoDemo, pr.Number)
	sc.sc.GiteaTitle = fmt.Sprintf("PR #%d — обе проверки success и комментарий Jenkins", pr.Number)

	// Даём сервису несколько циклов опроса без джобы, затем создаём её.
	time.Sleep(2 * time.Second)
	jobName := fx.createJenkinsJob(t, sc, pr.Number, fmt.Sprintf("E2E build for pull request #%d (all checks pass)", pr.Number))
	sc.sc.JenkinsURL = fx.jenkinsJobURL(jobName)
	sc.sc.JenkinsTitle = fmt.Sprintf("Джоба %s — успешная сборка", jobName)
	fx.triggerBuild(t, sc, jobName)

	statuses := fx.waitStatusContexts(t, sc, repoDemo, pr.Head.SHA,
		[]string{ctxFileBlacklist, ctxConventionalCommits}, waitTimeout)
	fileStatus := statusByContext(statuses, ctxFileBlacklist)
	convStatus := statusByContext(statuses, ctxConventionalCommits)

	sc.check(t, "file_blacklist: статус", fileStatus.effectiveState() == "success",
		"success", fileStatus.effectiveState())
	sc.check(t, "file_blacklist: описание", fileStatus.Description == "Файлы из чёрного списка не изменены",
		"Файлы из чёрного списка не изменены", fileStatus.Description)
	sc.check(t, "conventional_commits: статус", convStatus.effectiveState() == "success",
		"success", convStatus.effectiveState())
	sc.check(t, "conventional_commits: описание", convStatus.Description == "Все коммиты соответствуют Conventional Commits",
		"Все коммиты соответствуют Conventional Commits", convStatus.Description)

	comments := fx.waitComment(t, sc, repoDemo, pr.Number,
		[]string{"Jenkins job", jobName, fx.jenkinsJobURL(jobName)}, waitTimeout)
	sc.check(t, "комментарий Jenkins в PR",
		containsComment(comments, []string{"Jenkins job", jobName, fx.jenkinsJobURL(jobName)}),
		fmt.Sprintf("комментарий со ссылкой на %s", fx.jenkinsJobURL(jobName)),
		fmt.Sprintf("найдено комментариев: %d", len(comments)))

	build := fx.waitBuildSuccess(t, sc, jobName, 60*time.Second)
	sc.check(t, "сборка Jenkins завершилась успешно", build.Result == "SUCCESS",
		"SUCCESS", fmt.Sprintf("%s (#%d)", build.Result, build.Number))

	fx.captureFinalState(t, sc, repoDemo, pr.Number, pr.Head.SHA)
}

// TestE2E_FileBlacklistFailure проверяет провал file_blacklist при изменении
// файла из чёрного списка; conventional_commits при этом остаётся success.
func TestE2E_FileBlacklistFailure(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"file-blacklist-failure",
		"PR изменяет файл secrets/**: проверка file_blacklist публикует failure с путём нарушителя, conventional_commits — success.",
	)
	t.Cleanup(func() { sc.finish(t) })

	branch := "e2e/blacklist-" + uniq
	filePath := "secrets/token-" + uniq + ".txt"
	commitMessage := "feat: add secret token " + uniq
	pr := fx.openPR(t, sc, repoDemo, branch, filePath, "secret", commitMessage, "E2E blacklist failure "+uniq)

	sc.sc.GiteaURL = fx.giteaPRURL(repoDemo, pr.Number)
	sc.sc.GiteaTitle = fmt.Sprintf("PR #%d — file_blacklist failure", pr.Number)

	jobName := fx.createJenkinsJob(t, sc, pr.Number, fmt.Sprintf("E2E build for pull request #%d (blacklist failure)", pr.Number))
	sc.sc.JenkinsURL = fx.jenkinsJobURL(jobName)
	sc.sc.JenkinsTitle = fmt.Sprintf("Джоба %s — создана для PR с file_blacklist failure", jobName)

	statuses := fx.waitStatusContexts(t, sc, repoDemo, pr.Head.SHA,
		[]string{ctxFileBlacklist, ctxConventionalCommits}, waitTimeout)
	fileStatus := statusByContext(statuses, ctxFileBlacklist)
	convStatus := statusByContext(statuses, ctxConventionalCommits)

	sc.check(t, "file_blacklist: статус", fileStatus.effectiveState() == "failure",
		"failure", fileStatus.effectiveState())
	sc.check(t, "file_blacklist: в описании указан изменённый файл",
		strings.Contains(fileStatus.Description, filePath),
		"описание содержит "+filePath, fileStatus.Description)
	sc.check(t, "file_blacklist: базовое описание failure",
		strings.Contains(fileStatus.Description, "Изменены файлы из чёрного списка"),
		"Изменены файлы из чёрного списка", fileStatus.Description)
	sc.check(t, "conventional_commits: статус", convStatus.effectiveState() == "success",
		"success", convStatus.effectiveState())

	comments := fx.waitComment(t, sc, repoDemo, pr.Number,
		[]string{"Jenkins job", jobName}, waitTimeout)
	sc.check(t, "комментарий Jenkins в PR",
		containsComment(comments, []string{"Jenkins job", jobName}),
		"комментарий с найденной джобой Jenkins", fmt.Sprintf("найдено комментариев: %d", len(comments)))

	fx.captureFinalState(t, sc, repoDemo, pr.Number, pr.Head.SHA)
}

// TestE2E_ConventionalCommitsFailure проверяет провал conventional_commits
// для коммита без Conventional Commits, статус failure и комментарий со списком нарушений.
func TestE2E_ConventionalCommitsFailure(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"conventional-commits-failure",
		"PR с коммитом в неправильном формате: file_blacklist — success, conventional_commits — failure с SHA и заголовком, в PR добавляется комментарий со списком некорректных коммитов.",
	)
	t.Cleanup(func() { sc.finish(t) })

	branch := "e2e/conventional-" + uniq
	filePath := "notes-" + uniq + ".txt"
	invalidSubject := "bad commit message " + uniq
	pr := fx.openPR(t, sc, repoDemo, branch, filePath, "notes", invalidSubject, "E2E conventional failure "+uniq)

	sc.sc.GiteaURL = fx.giteaPRURL(repoDemo, pr.Number)
	sc.sc.GiteaTitle = fmt.Sprintf("PR #%d — conventional_commits failure и комментарий с нарушением", pr.Number)

	jobName := fx.createJenkinsJob(t, sc, pr.Number, fmt.Sprintf("E2E build for pull request #%d (conventional failure)", pr.Number))
	sc.sc.JenkinsURL = fx.jenkinsJobURL(jobName)
	sc.sc.JenkinsTitle = fmt.Sprintf("Джоба %s — создана для PR с conventional_commits failure", jobName)

	statuses := fx.waitStatusContexts(t, sc, repoDemo, pr.Head.SHA,
		[]string{ctxFileBlacklist, ctxConventionalCommits}, waitTimeout)
	fileStatus := statusByContext(statuses, ctxFileBlacklist)
	convStatus := statusByContext(statuses, ctxConventionalCommits)

	sc.check(t, "file_blacklist: статус", fileStatus.effectiveState() == "success",
		"success", fileStatus.effectiveState())
	sc.check(t, "conventional_commits: статус", convStatus.effectiveState() == "failure",
		"failure", convStatus.effectiveState())
	sc.check(t, "conventional_commits: описание содержит невалидный заголовок",
		strings.Contains(convStatus.Description, invalidSubject),
		"описание содержит "+invalidSubject, convStatus.Description)

	required := []string{
		"Проверка Conventional Commits не пройдена",
		ctxConventionalCommits,
		strings.ToLower(invalidSubject),
	}
	comments := fx.waitComment(t, sc, repoDemo, pr.Number, []string{
		"Проверка Conventional Commits не пройдена",
		ctxConventionalCommits,
	}, waitTimeout)
	foundInvalid := false
	for _, c := range comments {
		if strings.Contains(strings.ToLower(c.Body), strings.ToLower(invalidSubject)) &&
			strings.Contains(c.Body, "Проверка Conventional Commits не пройдена") &&
			strings.Contains(c.Body, ctxConventionalCommits) {
			foundInvalid = true
			break
		}
	}
	sc.check(t, "комментарий о нарушении Conventional Commits в PR", foundInvalid,
		"комментарий содержит "+strings.Join(required, ", "),
		fmt.Sprintf("найдено комментариев: %d", len(comments)))

	// Убеждаемся, что комментарий о нарушении не заменён комментарием Jenkins.
	comments = fx.waitComment(t, sc, repoDemo, pr.Number, []string{"Jenkins job", jobName}, waitTimeout)
	sc.check(t, "комментарий Jenkins также опубликован",
		containsComment(comments, []string{"Jenkins job", jobName}),
		"комментарий с найденной джобой Jenkins", fmt.Sprintf("найдено комментариев: %d", len(comments)))

	fx.captureFinalState(t, sc, repoDemo, pr.Number, pr.Head.SHA)
}

// TestE2E_SynchronizedUpdatesStatuses проверяет, что при добавлении коммита
// в ветку PR статусы обеих проверок обновляются на новом head SHA.
func TestE2E_SynchronizedUpdatesStatuses(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"synchronized-updates-statuses",
		"После открытия PR добавляется коммит с файлом secrets/** и невалидным сообщением: по событию synchronized статусы на новом head SHA меняются с success на failure, появляется комментарий о нарушении Conventional Commits; комментарий Jenkins не дублируется.",
	)
	t.Cleanup(func() { sc.finish(t) })

	branch := "e2e/sync-" + uniq
	initialFile := "docs/sync-initial-" + uniq + ".md"
	pr := fx.openPR(t, sc, repoDemo, branch, initialFile, "initial", "fix: add initial note "+uniq, "E2E synchronized "+uniq)

	sc.sc.GiteaURL = fx.giteaPRURL(repoDemo, pr.Number)
	sc.sc.GiteaTitle = fmt.Sprintf("PR #%d — статусы обновлены после synchronized", pr.Number)

	jobName := fx.createJenkinsJob(t, sc, pr.Number, fmt.Sprintf("E2E build for pull request #%d (synchronized)", pr.Number))
	sc.sc.JenkinsURL = fx.jenkinsJobURL(jobName)
	sc.sc.JenkinsTitle = fmt.Sprintf("Джоба %s — создана для PR со synchronized", jobName)

	initialStatuses := fx.waitStatusContexts(t, sc, repoDemo, pr.Head.SHA,
		[]string{ctxFileBlacklist, ctxConventionalCommits}, waitTimeout)
	initialFileStatus := statusByContext(initialStatuses, ctxFileBlacklist)
	initialConvStatus := statusByContext(initialStatuses, ctxConventionalCommits)
	sc.check(t, "исходный file_blacklist: статус", initialFileStatus.effectiveState() == "success",
		"success", initialFileStatus.effectiveState())
	sc.check(t, "исходный conventional_commits: статус", initialConvStatus.effectiveState() == "success",
		"success", initialConvStatus.effectiveState())

	secondFile := "secrets/sync-" + uniq + ".txt"
	invalidSubject := "broken commit message " + uniq
	sc.requireNoError(t, "добавить коммит в ветку PR",
		fx.gitea.createFile(repoDemo, branch, secondFile, "secret", invalidSubject))

	newSHA, err := waitPRHead(fx, repoDemo, pr.Number, pr.Head.SHA)
	sc.requireNoError(t, "head SHA pull request обновился", err)

	newStatuses := fx.waitStatusContexts(t, sc, repoDemo, newSHA,
		[]string{ctxFileBlacklist, ctxConventionalCommits}, waitTimeout)
	newFileStatus := statusByContext(newStatuses, ctxFileBlacklist)
	newConvStatus := statusByContext(newStatuses, ctxConventionalCommits)
	sc.check(t, "новый file_blacklist: статус", newFileStatus.effectiveState() == "failure",
		"failure", newFileStatus.effectiveState())
	sc.check(t, "новый file_blacklist: путь нарушителя в описании",
		strings.Contains(newFileStatus.Description, secondFile),
		"описание содержит "+secondFile, newFileStatus.Description)
	sc.check(t, "новый conventional_commits: статус", newConvStatus.effectiveState() == "failure",
		"failure", newConvStatus.effectiveState())
	sc.check(t, "новый conventional_commits: заголовок нарушения в описании",
		strings.Contains(newConvStatus.Description, invalidSubject),
		"описание содержит "+invalidSubject, newConvStatus.Description)

	comments := fx.waitComment(t, sc, repoDemo, pr.Number,
		[]string{"Проверка Conventional Commits не пройдена", strings.ToLower(invalidSubject)}, waitTimeout)
	foundInvalid := false
	jenkinsCommentCount := 0
	for _, c := range comments {
		if strings.Contains(strings.ToLower(c.Body), strings.ToLower(invalidSubject)) &&
			strings.Contains(c.Body, "Проверка Conventional Commits не пройдена") {
			foundInvalid = true
		}
		if strings.Contains(c.Body, jobName) {
			jenkinsCommentCount++
		}
	}
	sc.check(t, "комментарий о нарушении после synchronized", foundInvalid,
		"комментарий содержит невалидный коммит", fmt.Sprintf("найдено комментариев: %d", len(comments)))
	sc.check(t, "комментарий Jenkins опубликован один раз", jenkinsCommentCount == 1,
		"1 комментарий", fmt.Sprintf("%d комментариев", jenkinsCommentCount))

	fx.captureFinalState(t, sc, repoDemo, pr.Number, newSHA)
}

// TestE2E_JenkinsJobTimeoutComment проверяет таймаут ожидания джобы Jenkins:
// для репозитория с коротким timeout сервис публикует комментарий об отсутствии джобы.
func TestE2E_JenkinsJobTimeoutComment(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"jenkins-job-timeout",
		"PR в репозитории с timeout 3s без соответствующей джобы Jenkins: сервис не находит джобу за отведённое время и публикует комментарий об отсутствии.",
	)
	t.Cleanup(func() { sc.finish(t) })

	branch := "e2e/timeout-" + uniq
	filePath := "docs/timeout-" + uniq + ".md"
	pr := fx.openPR(t, sc, repoTimeout, branch, filePath, "timeout", "feat: add timeout case "+uniq, "E2E Jenkins timeout "+uniq)

	sc.sc.GiteaURL = fx.giteaPRURL(repoTimeout, pr.Number)
	sc.sc.GiteaTitle = fmt.Sprintf("PR #%d — комментарий об отсутствии джобы Jenkins (timeout)", pr.Number)

	required := []string{
		"Jenkins job not detected",
		fmt.Sprintf("PR %d", pr.Number),
		"3s",
	}
	comments := fx.waitComment(t, sc, repoTimeout, pr.Number, required, 15*time.Second)
	sc.check(t, "комментарий об отсутствии джобы Jenkins",
		containsComment(comments, required),
		"комментарий содержит: "+strings.Join(required, ", "),
		fmt.Sprintf("найдено комментариев: %d", len(comments)))
	sc.check(t, "PR не имеет статусов проверок",
		len(comments) > 0 && !commentsContainStatusMarker(comments),
		"комментарий только о таймауте Jenkins",
		fmt.Sprintf("найдено комментариев: %d", len(comments)))

	fx.captureFinalState(t, sc, repoTimeout, pr.Number, pr.Head.SHA)
}

// TestE2E_OpenPRsCheckSuccess проверяет успешный сценарий open_prs:
// в репозитории нет открытого PR с названием, подходящим под title_patterns,
// поэтому публикуется статус success; комментарий проверки не создаётся.
func TestE2E_OpenPRsCheckSuccess(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"open-prs-check-success",
		"PR в репозитории без открытых PR с запрещённым названием: проверка open_prs публикует статус success и не оставляет комментарий в PR.",
	)
	t.Cleanup(func() { sc.finish(t) })

	fx.closeAllOpenPRs(t, sc, repoOpenPRs)

	branch := "e2e/openprs-ok-" + uniq
	filePath := "docs/openprs-ok-" + uniq + ".md"
	pr := fx.openPR(t, sc, repoOpenPRs, branch, filePath, "ok", "feat: add open prs baseline "+uniq, "E2E open_prs baseline "+uniq)
	fx.closePRInCleanup(t, repoOpenPRs, pr.Number)

	sc.sc.GiteaURL = fx.giteaPRURL(repoOpenPRs, pr.Number)
	sc.sc.GiteaTitle = fmt.Sprintf("PR #%d — open_prs success", pr.Number)

	jobName := fx.createOpenPRsJenkinsJob(t, sc, pr.Number, fmt.Sprintf("E2E build for pull request #%d (open_prs success)", pr.Number))
	sc.sc.JenkinsURL = fx.jenkinsJobURL(jobName)
	sc.sc.JenkinsTitle = fmt.Sprintf("Джоба %s — создана для PR с open_prs success", jobName)

	statuses := fx.waitStatusContexts(t, sc, repoOpenPRs, pr.Head.SHA, []string{ctxOpenPRs}, waitTimeout)
	openStatus := statusByContext(statuses, ctxOpenPRs)
	sc.check(t, "open_prs: статус", openStatus.effectiveState() == "success",
		"success", openStatus.effectiveState())
	sc.check(t, "open_prs: описание", openStatus.Description == "Открытых pull request с подходящим названием нет",
		"Открытых pull request с подходящим названием нет", openStatus.Description)

	comments := fx.waitComment(t, sc, repoOpenPRs, pr.Number,
		[]string{"Jenkins job", jobName}, waitTimeout)
	sc.check(t, "open_prs: комментарий проверки не опубликован",
		!commentsContainOpenPRsMarker(comments),
		"нет комментария проверки open_prs",
		fmt.Sprintf("найдено комментариев: %d", len(comments)))

	fx.captureFinalState(t, sc, repoOpenPRs, pr.Number, pr.Head.SHA)
}

// TestE2E_OpenPRsCheckFailure проверяет провал open_prs при наличии в том же
// репозитории открытого PR "WIP: Automerge failure to dev...": статус failure
// с названием нарушителя, комментарий проверки не публикуется.
func TestE2E_OpenPRsCheckFailure(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"open-prs-check-failure",
		"В репозитории открыт PR \"WIP: Automerge failure to dev ...\" и новый обычный PR: проверка open_prs публикует статус failure с номером и названием нарушителя, комментарий в PR не создаётся.",
	)
	t.Cleanup(func() { sc.finish(t) })

	fx.closeAllOpenPRs(t, sc, repoOpenPRs)

	blockerTitle := "WIP: Automerge failure to dev " + uniq
	blockerBranch := "e2e/openprs-wip-" + uniq
	blocker := fx.openPR(t, sc, repoOpenPRs, blockerBranch, "docs/openprs-wip-"+uniq+".md",
		"blocker", "feat: add blocker marker "+uniq, blockerTitle)
	fx.closePRInCleanup(t, repoOpenPRs, blocker.Number)
	fx.createOpenPRsJenkinsJob(t, sc, blocker.Number, fmt.Sprintf("E2E build for pull request #%d (open_prs blocker)", blocker.Number))

	blockerStatuses := fx.waitStatusContexts(t, sc, repoOpenPRs, blocker.Head.SHA, []string{ctxOpenPRs}, waitTimeout)
	blockerStatus := statusByContext(blockerStatuses, ctxOpenPRs)
	sc.check(t, "open_prs: собственный PR с запрещённым названием получает failure",
		blockerStatus.effectiveState() == "failure",
		"failure", blockerStatus.effectiveState())

	subjectBranch := "e2e/openprs-subject-" + uniq
	subjectTitle := "E2E open_prs subject " + uniq
	subject := fx.openPR(t, sc, repoOpenPRs, subjectBranch, "docs/openprs-subject-"+uniq+".md",
		"subject", "feat: add subject file "+uniq, subjectTitle)
	fx.closePRInCleanup(t, repoOpenPRs, subject.Number)

	sc.sc.GiteaURL = fx.giteaPRURL(repoOpenPRs, subject.Number)
	sc.sc.GiteaTitle = fmt.Sprintf("PR #%d — open_prs failure из-за PR #%d", subject.Number, blocker.Number)

	jobName := fx.createOpenPRsJenkinsJob(t, sc, subject.Number, fmt.Sprintf("E2E build for pull request #%d (open_prs failure)", subject.Number))
	sc.sc.JenkinsURL = fx.jenkinsJobURL(jobName)
	sc.sc.JenkinsTitle = fmt.Sprintf("Джоба %s — создана для PR с open_prs failure", jobName)

	statuses := fx.waitStatusContexts(t, sc, repoOpenPRs, subject.Head.SHA, []string{ctxOpenPRs}, waitTimeout)
	openStatus := statusByContext(statuses, ctxOpenPRs)
	sc.check(t, "open_prs: статус", openStatus.effectiveState() == "failure",
		"failure", openStatus.effectiveState())
	sc.check(t, "open_prs: описание содержит базовый текст failure",
		strings.Contains(openStatus.Description, "Найден открытый pull request с подходящим названием"),
		"Найден открытый pull request с подходящим названием", openStatus.Description)
	sc.check(t, "open_prs: описание содержит номер и название открытого PR-нарушителя",
		strings.Contains(openStatus.Description, fmt.Sprintf("#%d:", blocker.Number)) &&
			strings.Contains(openStatus.Description, blockerTitle),
		fmt.Sprintf("#%d: %s", blocker.Number, blockerTitle), openStatus.Description)

	comments := fx.waitComment(t, sc, repoOpenPRs, subject.Number,
		[]string{"Jenkins job", jobName}, waitTimeout)
	openPRCommentFound := false
	for _, c := range comments {
		if strings.Contains(c.Body, ctxOpenPRs) ||
			strings.Contains(c.Body, "Найден открытый pull request с подходящим названием") ||
			strings.Contains(c.Body, blockerTitle) {
			openPRCommentFound = true
			break
		}
	}
	sc.check(t, "open_prs: комментарий проверки не опубликован", !openPRCommentFound,
		"только статус коммита без комментария проверки",
		fmt.Sprintf("найдено комментариев: %d", len(comments)))

	fx.captureFinalState(t, sc, repoOpenPRs, subject.Number, subject.Head.SHA)
}

// TestE2E_OpenPRsCheckSkipped проверяет пропуск open_prs для PR с названием
// из skip_title_patterns: при наличии открытого WIP-блокера публикуется success
// с описанием пропуска и без комментария проверки в PR.
func TestE2E_OpenPRsCheckSkipped(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"open-prs-check-skipped",
		"В репозитории открыт PR \"WIP: Automerge failure to dev ...\", а проверяемый PR имеет название \"[FIX_AUTOMERGE] ...\": проверка open_prs пропускает его, публикует success с описанием пропуска и не оставляет комментарий в PR.",
	)
	t.Cleanup(func() { sc.finish(t) })

	fx.closeAllOpenPRs(t, sc, repoOpenPRs)

	blockerTitle := "WIP: Automerge failure to dev " + uniq
	blockerBranch := "e2e/openprs-skip-wip-" + uniq
	blocker := fx.openPR(t, sc, repoOpenPRs, blockerBranch, "docs/openprs-skip-wip-"+uniq+".md",
		"blocker", "feat: add skip blocker marker "+uniq, blockerTitle)
	fx.closePRInCleanup(t, repoOpenPRs, blocker.Number)
	fx.createOpenPRsJenkinsJob(t, sc, blocker.Number, fmt.Sprintf("E2E build for pull request #%d (open_prs skip blocker)", blocker.Number))
	fx.waitStatusContexts(t, sc, repoOpenPRs, blocker.Head.SHA, []string{ctxOpenPRs}, waitTimeout)

	skippedBranch := "e2e/openprs-skip-fix-" + uniq
	skippedTitle := "[FIX_AUTOMERGE] fix automerge " + uniq
	skipped := fx.openPR(t, sc, repoOpenPRs, skippedBranch, "docs/openprs-skip-fix-"+uniq+".md",
		"fix", "feat: fix automerge "+uniq, skippedTitle)
	fx.closePRInCleanup(t, repoOpenPRs, skipped.Number)

	sc.sc.GiteaURL = fx.giteaPRURL(repoOpenPRs, skipped.Number)
	sc.sc.GiteaTitle = fmt.Sprintf("PR #%d — open_prs пропущен для [FIX_AUTOMERGE]", skipped.Number)

	jobName := fx.createOpenPRsJenkinsJob(t, sc, skipped.Number, fmt.Sprintf("E2E build for pull request #%d (open_prs skipped)", skipped.Number))
	sc.sc.JenkinsURL = fx.jenkinsJobURL(jobName)
	sc.sc.JenkinsTitle = fmt.Sprintf("Джоба %s — создана для PR с пропуском open_prs", jobName)

	statuses := fx.waitStatusContexts(t, sc, repoOpenPRs, skipped.Head.SHA, []string{ctxOpenPRs}, waitTimeout)
	openStatus := statusByContext(statuses, ctxOpenPRs)
	sc.check(t, "open_prs: статус пропущенного PR", openStatus.effectiveState() == "success",
		"success", openStatus.effectiveState())
	sc.check(t, "open_prs: описание указывает на пропуск ПР",
		strings.Contains(openStatus.Description, "ПР пропущен"),
		"описание содержит \"ПР пропущен\"", openStatus.Description)

	comments := fx.waitComment(t, sc, repoOpenPRs, skipped.Number,
		[]string{"Jenkins job", jobName}, waitTimeout)
	sc.check(t, "open_prs: комментарий проверки не опубликован",
		!commentsContainOpenPRsMarker(comments),
		"только статус коммита без комментария проверки",
		fmt.Sprintf("найдено комментариев: %d", len(comments)))

	fx.captureFinalState(t, sc, repoOpenPRs, skipped.Number, skipped.Head.SHA)
}

func commentsContainOpenPRsMarker(comments []issueComment) bool {
	for _, c := range comments {
		if strings.Contains(c.Body, ctxOpenPRs) ||
			strings.Contains(c.Body, "Найден открытый pull request с подходящим названием") {
			return true
		}
	}
	return false
}

func waitPRHead(fx *fixture, repo string, index int64, oldSHA string) (string, error) {
	var head string
	err := waitFor(10*time.Second, "обновление head SHA pull request", func() (bool, error) {
		pr, err := fx.gitea.getPR(repo, index)
		if err != nil {
			return false, err
		}
		head = pr.Head.SHA
		return head != "" && head != oldSHA, nil
	})
	return head, err
}

func commentsContainStatusMarker(comments []issueComment) bool {
	for _, c := range comments {
		if strings.Contains(c.Body, ctxFileBlacklist) || strings.Contains(c.Body, ctxConventionalCommits) {
			return true
		}
	}
	return false
}

// TestE2E_TriggerEventSelectionReopened проверяет выбор события триггером:
// триггер с events: [opened] публикует комментарий только при создании PR,
// а триггер с events: [reopened] — только при повторном открытии PR.
func TestE2E_TriggerEventSelectionReopened(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"trigger-event-selection-reopened",
		"PR в репозитории с двумя триггерами jenkins_job_link (events: [opened] и events: [reopened]): при создании публикуется комментарий opened-триггера, при повторном открытии — отдельный комментарий reopened-триггера.",
	)
	t.Cleanup(func() { sc.finish(t) })

	branch := "e2e/reopened-" + uniq
	filePath := "docs/reopened-" + uniq + ".md"
	pr := fx.openPR(t, sc, repoDemo, branch, filePath, "reopen", "feat: add reopened trigger note "+uniq, "E2E reopened trigger "+uniq)

	sc.sc.GiteaURL = fx.giteaPRURL(repoDemo, pr.Number)
	sc.sc.GiteaTitle = fmt.Sprintf("PR #%d — выбор события триггером (reopened)", pr.Number)

	jobName := fx.createJenkinsJob(t, sc, pr.Number, fmt.Sprintf("E2E build for pull request #%d (reopened trigger)", pr.Number))
	sc.sc.JenkinsURL = fx.jenkinsJobURL(jobName)
	sc.sc.JenkinsTitle = fmt.Sprintf("Джоба %s — создана для PR со сценарием reopened", jobName)

	openedRequired := []string{"Jenkins job", jobName, "detected:"}
	openedComments := fx.waitComment(t, sc, repoDemo, pr.Number, openedRequired, waitTimeout)
	sc.check(t, "комментарий opened-триггера при создании PR",
		containsComment(openedComments, openedRequired),
		"комментарий содержит: "+strings.Join(openedRequired, ", "),
		fmt.Sprintf("найдено комментариев: %d", len(openedComments)))
	sc.check(t, "комментарий reopened-триггера не публикуется при opened",
		!containsComment(openedComments, []string{"on reopened:"}),
		"нет комментария с on reopened:",
		fmt.Sprintf("найдено комментариев: %d", len(openedComments)))

	sc.requireNoError(t, "закрыть PR", fx.gitea.closePR(repoDemo, pr.Number))
	sc.requireNoError(t, "дождаться закрытия PR", waitFor(10*time.Second, "PR закрыт", func() (bool, error) {
		current, err := fx.gitea.getPR(repoDemo, pr.Number)
		if err != nil {
			return false, err
		}
		return current.State == "closed", nil
	}))
	sc.requireNoError(t, "повторно открыть PR", fx.gitea.reopenPR(repoDemo, pr.Number))

	reopenedRequired := []string{"on reopened:", jobName, fx.jenkinsJobURL(jobName)}
	comments := fx.waitComment(t, sc, repoDemo, pr.Number, reopenedRequired, waitTimeout)
	sc.check(t, "комментарий reopened-триггера при повторном открытии PR",
		containsComment(comments, reopenedRequired),
		"комментарий содержит: "+strings.Join(reopenedRequired, ", "),
		fmt.Sprintf("найдено комментариев: %d", len(comments)))

	detectedCount, reopenedCount := 0, 0
	for _, c := range comments {
		if strings.Contains(c.Body, "detected:") && strings.Contains(c.Body, jobName) {
			detectedCount++
		}
		if strings.Contains(c.Body, "on reopened:") && strings.Contains(c.Body, jobName) {
			reopenedCount++
		}
	}
	sc.check(t, "opened-триггер не сработал повторно на reopened", detectedCount == 1,
		"1 комментарий opened-триггера", fmt.Sprintf("%d комментариев", detectedCount))
	sc.check(t, "reopened-триггер опубликовал один комментарий", reopenedCount == 1,
		"1 комментарий reopened-триггера", fmt.Sprintf("%d комментариев", reopenedCount))

	fx.captureFinalState(t, sc, repoDemo, pr.Number, pr.Head.SHA)
}

// TestE2E_MetricsEndpoint проверяет эндпоинт /metrics в стенде:
// запрос без токена получает 401 с WWW-Authenticate: Bearer, с валидным
// Bearer-токеном — OpenMetrics-экспозицию с базовыми метриками и без секретов.
func TestE2E_MetricsEndpoint(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"metrics-endpoint",
		"GET /metrics без заголовка Authorization возвращает 401 с WWW-Authenticate: Bearer, с bearer-токеном — 200 OpenMetrics с базовыми метриками без секретов в теле.",
	)
	t.Cleanup(func() { sc.finish(t) })

	env := fx.env
	client := &http.Client{Timeout: 10 * time.Second}
	metricsURL := env.WebhookURL + "/metrics"

	// Запрос без заголовка Authorization.
	resp, err := client.Get(metricsURL)
	sc.requireNoError(t, "GET /metrics без Authorization", err)
	unauthBody, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	sc.requireNoError(t, "прочитать тело 401 ответа /metrics", err)
	sc.check(t, "GET /metrics без токена: статус 401", resp.StatusCode == http.StatusUnauthorized,
		"401", fmt.Sprintf("%d", resp.StatusCode))
	sc.check(t, "GET /metrics без токена: WWW-Authenticate Bearer",
		strings.Contains(resp.Header.Get("WWW-Authenticate"), "Bearer"),
		"WWW-Authenticate содержит Bearer", resp.Header.Get("WWW-Authenticate"))
	sc.check(t, "401 тело не содержит метрик",
		!strings.Contains(string(unauthBody), "webhook_service_") && !strings.Contains(string(unauthBody), "# EOF"),
		"тело без экспозиции метрик", truncateForError(unauthBody))

	// Запрос с валидным Bearer-токеном.
	req, err := http.NewRequest(http.MethodGet, metricsURL, nil)
	sc.requireNoError(t, "создать запрос GET /metrics с токеном", err)
	req.Header.Set("Authorization", "Bearer "+env.MetricsToken)
	resp, err = client.Do(req)
	sc.requireNoError(t, "GET /metrics с Authorization", err)
	metricsBody, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	sc.requireNoError(t, "прочитать тело ответа /metrics", err)
	body := string(metricsBody)

	sc.check(t, "GET /metrics с токеном: статус 200", resp.StatusCode == http.StatusOK,
		"200", fmt.Sprintf("%d", resp.StatusCode))
	sc.check(t, "GET /metrics: OpenMetrics Content-Type",
		resp.Header.Get("Content-Type") == "application/openmetrics-text; version=1.0.0; charset=utf-8",
		"application/openmetrics-text; version=1.0.0; charset=utf-8", resp.Header.Get("Content-Type"))
	sc.check(t, "GET /metrics: тело завершается # EOF", strings.HasSuffix(body, "# EOF\n"),
		"# EOF\\n", tailForError(body, 40))
	sc.check(t, "GET /metrics: есть webhook_service_events_processed_total",
		strings.Contains(body, "webhook_service_events_processed_total"),
		"серия webhook_service_events_processed_total", "не найдена")
	sc.check(t, "GET /metrics: есть go_goroutines",
		strings.Contains(body, "go_goroutines"),
		"серия go_goroutines", "не найдена")
	sc.check(t, "GET /metrics: тело не содержит секрет вебхука",
		!strings.Contains(body, env.WebhookSecret),
		"без E2E_WEBHOOK_SECRET", "секрет найден в теле")
	sc.check(t, "GET /metrics: тело не содержит токен метрик",
		!strings.Contains(body, env.MetricsToken),
		"без E2E_METRICS_TOKEN", "токен найден в теле")
}

func tailForError(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// TestE2E_GrafanaDashboard проверяет мониторинговый контур стенда:
// Prometheus успешно скрейпит webhook-service, Grafana загрузила
// провижиненный дашборд Webhook Service и может выполнять запросы к Prometheus.
// URL дашборда сохраняется в сценарий, чтобы генератор отчёта сделал скриншот.
func TestE2E_GrafanaDashboard(t *testing.T) {
	fx := mustFixture(t)
	sc := newScenario(
		"grafana-dashboard",
		"Prometheus собирает метрики webhook-service, Grafana загружает провижиненный дашборд Webhook Service с панелями HTTP, вебхуков, обработки событий, очереди и среды выполнения; скриншот дашборда включается в отчёт.",
	)
	t.Cleanup(func() { sc.finish(t) })

	env := fx.env
	client := &http.Client{Timeout: 10 * time.Second}

	// Prometheus scrape target webhook-service должен быть активен.
	var upResults []prometheusQueryResult
	err := waitFor(webhookHealthTimeout, "Prometheus скрейпит webhook-service", func() (bool, error) {
		results, err := prometheusQuery(client, env.PrometheusURL, `up{job="webhook-service"}`)
		if err != nil {
			return false, err
		}
		upResults = results
		return len(results) > 0 && prometheusResultValue(results[0]) == "1", nil
	})
	sc.requireNoError(t, "Prometheus скрейпит webhook-service", err)
	sc.check(t, "Prometheus: цель webhook-service активна",
		len(upResults) > 0 && prometheusResultValue(upResults[0]) == "1",
		"up=1", fmt.Sprintf("%v", upResults))

	// Метрики сервиса должны быть доступны в Prometheus.
	var metricResults []prometheusQueryResult
	err = waitFor(webhookHealthTimeout, "метрики webhook-service в Prometheus", func() (bool, error) {
		results, err := prometheusQuery(client, env.PrometheusURL, "webhook_service_http_requests_total")
		if err != nil {
			return false, err
		}
		metricResults = results
		return len(results) > 0, nil
	})
	sc.requireNoError(t, "метрики webhook-service в Prometheus", err)
	sc.check(t, "Prometheus: есть webhook_service_http_requests_total",
		len(metricResults) > 0, "непустой результат запроса", fmt.Sprintf("серий: %d", len(metricResults)))

	// Grafana должна отвечать на health-запрос.
	err = waitFor(webhookHealthTimeout, "Grafana доступна", func() (bool, error) {
		code, body, err := grafanaAPIRequest(client, http.MethodGet, env.GrafanaURL, "/api/health", env.GrafanaUser, env.GrafanaPassword)
		if err != nil {
			return false, err
		}
		if code != http.StatusOK {
			return false, fmt.Errorf("grafana health status %d: %s", code, truncateForError(body))
		}
		return true, nil
	})
	sc.requireNoError(t, "Grafana доступна", err)
	sc.check(t, "Grafana: health-check", err == nil, "200 OK", "200 OK")

	// Провижиненный дашборд должен быть загружен и содержать панели.
	var dashboard struct {
		Dashboard struct {
			UID    string `json:"uid"`
			Title  string `json:"title"`
			Panels []any  `json:"panels"`
		} `json:"dashboard"`
		Meta struct {
			URL string `json:"url"`
		} `json:"meta"`
	}
	err = waitFor(waitTimeout, "дашборд Webhook Service загружен в Grafana", func() (bool, error) {
		code, body, err := grafanaAPIRequest(client, http.MethodGet, env.GrafanaURL, "/api/dashboards/uid/webhook-service", env.GrafanaUser, env.GrafanaPassword)
		if err != nil {
			return false, err
		}
		if code != http.StatusOK {
			return false, fmt.Errorf("grafana dashboard status %d: %s", code, truncateForError(body))
		}
		var payload struct {
			Dashboard struct {
				UID    string `json:"uid"`
				Title  string `json:"title"`
				Panels []any  `json:"panels"`
			} `json:"dashboard"`
			Meta struct {
				URL string `json:"url"`
			} `json:"meta"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return false, err
		}
		dashboard.Dashboard.UID = payload.Dashboard.UID
		dashboard.Dashboard.Title = payload.Dashboard.Title
		dashboard.Dashboard.Panels = payload.Dashboard.Panels
		dashboard.Meta.URL = payload.Meta.URL
		return payload.Dashboard.Title != "" && len(payload.Dashboard.Panels) >= 20 && payload.Meta.URL != "", nil
	})
	sc.requireNoError(t, "дашборд Webhook Service загружен в Grafana", err)
	sc.check(t, "Grafana: заголовок дашборда",
		dashboard.Dashboard.Title == "Webhook Service",
		"Webhook Service", dashboard.Dashboard.Title)
	sc.check(t, "Grafana: дашборд содержит панели",
		len(dashboard.Dashboard.Panels) >= 20,
		"не менее 20 панелей и строк", fmt.Sprintf("панелей: %d", len(dashboard.Dashboard.Panels)))
	sc.check(t, "Grafana: UID дашборда",
		dashboard.Dashboard.UID == "webhook-service",
		"webhook-service", dashboard.Dashboard.UID)

	// Grafana должна успешно выполнять запрос к Prometheus через datasource.
	code, dsBody, err := grafanaAPIRequest(client, http.MethodGet, env.GrafanaURL,
		"/api/datasources/proxy/uid/prometheus/api/v1/query?query=up", env.GrafanaUser, env.GrafanaPassword)
	sc.requireNoError(t, "Grafana выполняет запрос к Prometheus", err)
	var dsResp prometheusQueryResponse
	if err := json.Unmarshal(dsBody, &dsResp); err != nil {
		sc.check(t, "Grafana: datasource Prometheus отвечает", false, "JSON-ответ Prometheus", truncateForError(dsBody))
	} else {
		sc.check(t, "Grafana: datasource Prometheus отвечает",
			code == http.StatusOK && dsResp.Status == "success" && len(dsResp.Data.Result) > 0,
			"status=success и непустой результат", fmt.Sprintf("HTTP %d, status=%s", code, dsResp.Status))
	}

	dashboardURL := env.GrafanaURL + dashboard.Meta.URL
	separator := "?"
	if strings.Contains(dashboardURL, "?") {
		separator = "&"
	}
	dashboardURL += separator + "orgId=1&from=now-15m&to=now&refresh=5s"
	sc.sc.GrafanaURL = dashboardURL
	sc.sc.GrafanaTitle = "Grafana: Webhook Service (Prometheus)"
}
