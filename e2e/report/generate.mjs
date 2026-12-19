#!/usr/bin/env node
import { chromium } from 'playwright';
import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';

const env = process.env;
const resultsPath = path.resolve(env.E2E_RESULTS || path.join('reports', 'results.json'));
const outDir = path.resolve(env.E2E_REPORT_DIR || path.dirname(resultsPath));
const screenshotsDir = path.join(outDir, 'screenshots');
const markdownPath = path.join(outDir, 'e2e-report.md');
const pdfPath = path.join(outDir, 'e2e-report.pdf');

const giteaURL = trimSlash(env.GITEA_URL || 'http://localhost:3000');
const jenkinsURL = trimSlash(env.JENKINS_URL || 'http://localhost:8080');
const grafanaURL = trimSlash(env.GRAFANA_URL || 'http://localhost:3001');
const giteaUser = env.GITEA_USER || 'e2e';
const giteaPassword = env.GITEA_PASSWORD || 'e2e-password';
const jenkinsUser = env.JENKINS_USER || 'admin';
const jenkinsPassword = env.JENKINS_PASSWORD || 'admin';
const grafanaUser = env.GRAFANA_USER || 'admin';
const grafanaPassword = env.GRAFANA_PASSWORD || 'admin';

function trimSlash(value) {
  return value.replace(/\/+$/, '');
}

function readResults() {
  if (!fs.existsSync(resultsPath)) {
    throw new Error(`results.json не найден: ${resultsPath}. Сначала запустите e2e-тесты (go test -tags=e2e ./e2e/...).`);
  }
  return JSON.parse(fs.readFileSync(resultsPath, 'utf8'));
}

function escapeHtml(value) {
  return String(value ?? '')
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;')
    .replaceAll("'", '&#39;');
}

function escapeMarkdownCell(value) {
  return String(value ?? '')
    .replaceAll('|', '\\|')
    .replaceAll('\r', '')
    .replaceAll('\n', '<br>');
}

function formatDuration(ms) {
  if (!Number.isFinite(ms)) return '—';
  if (ms < 1000) return `${ms} мс`;
  return `${(ms / 1000).toFixed(2)} с`;
}

function formatDate(iso) {
  const date = iso ? new Date(iso) : new Date();
  if (Number.isNaN(date.getTime())) return String(iso || '');
  return date.toLocaleString('ru-RU', { timeZone: 'UTC' }) + ' UTC';
}

function uniqueComments(comments) {
  const grouped = new Map();
  for (const body of comments || []) {
    grouped.set(body, (grouped.get(body) || 0) + 1);
  }
  return [...grouped.entries()].map(([body, count]) => ({ body, count }));
}

async function captureScreenshots(results) {
  fs.rmSync(screenshotsDir, { recursive: true, force: true });
  fs.mkdirSync(screenshotsDir, { recursive: true });

  const captures = [];
  const errors = [];
  const browser = await chromium.launch({ headless: true });

  try {
    const giteaContext = await browser.newContext({
      viewport: { width: 1440, height: 1000 },
      deviceScaleFactor: 1,
    });
    const giteaPage = await giteaContext.newPage();
    giteaPage.setDefaultTimeout(20000);

    await giteaPage.goto(`${giteaURL}/user/login`, { waitUntil: 'domcontentloaded' });
    if (await giteaPage.locator('input[name="user_name"]').count()) {
      await giteaPage.fill('input[name="user_name"]', giteaUser);
      await giteaPage.fill('input[name="password"]', giteaPassword);
      await giteaPage.locator('button:has-text("Sign In")').first().click();
      await giteaPage
        .waitForURL((url) => !url.pathname.endsWith('/user/login'), { timeout: 15000 })
        .catch(() => {});
      await giteaPage.waitForTimeout(400);
    }

    for (const scenario of results.scenarios || []) {
      if (!scenario.giteaUrl) continue;
      const file = `${scenario.id}-gitea.png`;
      const target = path.join(screenshotsDir, file);
      try {
        await giteaPage.goto(scenario.giteaUrl, { waitUntil: 'domcontentloaded' });
        const firstContext = scenario.statuses?.[0]?.context;
        if (firstContext) {
          await giteaPage.getByText(firstContext, { exact: false }).first().waitFor({ state: 'visible', timeout: 10000 }).catch(() => {});
        }
        await giteaPage.waitForTimeout(600);
        await giteaPage.screenshot({ path: target, fullPage: true });
        captures.push({
          scenarioId: scenario.id,
          type: 'gitea',
          url: scenario.giteaUrl,
          title: scenario.giteaTitle || `Gitea PR (${scenario.id})`,
          file,
          path: target,
        });
        console.log(`[report] Gitea screenshot: ${target}`);
      } catch (err) {
        errors.push(`Gitea ${scenario.giteaUrl}: ${err.message}`);
      }
    }
    await giteaContext.close();

    const hasJenkins = (results.scenarios || []).some((s) => Boolean(s.jenkinsUrl));
    if (hasJenkins) {
      const jenkinsContext = await browser.newContext({
        viewport: { width: 1440, height: 1000 },
        deviceScaleFactor: 1,
      });
      const jenkinsPage = await jenkinsContext.newPage();
      jenkinsPage.setDefaultTimeout(20000);

      await jenkinsPage.goto(`${jenkinsURL}/login?from=%2F`, { waitUntil: 'domcontentloaded' });
      if (await jenkinsPage.locator('#j_username').count()) {
        await jenkinsPage.fill('#j_username', jenkinsUser);
        await jenkinsPage.fill('#j_password', jenkinsPassword);
        await jenkinsPage
          .locator('button[name="Submit"], input[name="Submit"], button[type="submit"]')
          .first()
          .click();
        await jenkinsPage
          .waitForURL((url) => !url.pathname.startsWith('/login'), { timeout: 15000 })
          .catch(() => {});
        await jenkinsPage.waitForTimeout(400);
      }

      for (const scenario of results.scenarios || []) {
        if (!scenario.jenkinsUrl) continue;
        const file = `${scenario.id}-jenkins.png`;
        const target = path.join(screenshotsDir, file);
        try {
          await jenkinsPage.goto(scenario.jenkinsUrl, { waitUntil: 'domcontentloaded' });
          await jenkinsPage.waitForTimeout(600);
          await jenkinsPage.screenshot({ path: target, fullPage: true });
          captures.push({
            scenarioId: scenario.id,
            type: 'jenkins',
            url: scenario.jenkinsUrl,
            title: scenario.jenkinsTitle || `Jenkins (${scenario.id})`,
            file,
            path: target,
          });
          console.log(`[report] Jenkins screenshot: ${target}`);
        } catch (err) {
          errors.push(`Jenkins ${scenario.jenkinsUrl}: ${err.message}`);
        }
      }
      await jenkinsContext.close();
    }

    const hasGrafana = (results.scenarios || []).some((s) => Boolean(s.grafanaUrl));
    if (hasGrafana) {
      const grafanaContext = await browser.newContext({
        viewport: { width: 1680, height: 1250 },
        deviceScaleFactor: 1,
      });
      const grafanaPage = await grafanaContext.newPage();
      grafanaPage.setDefaultTimeout(30000);

      await grafanaPage.goto(`${grafanaURL}/login`, { waitUntil: 'domcontentloaded' });
      const grafanaUserInput = grafanaPage.locator('input[name="user"]');
      await grafanaUserInput.waitFor({ state: 'visible', timeout: 15000 }).catch(() => {});
      if (await grafanaUserInput.count()) {
        await grafanaUserInput.fill(grafanaUser);
        await grafanaPage.fill('input[name="password"]', grafanaPassword);
        await grafanaPage.locator('button[type="submit"]').first().click();
        await grafanaPage.waitForTimeout(1000);
        // Grafana может предложить сменить пароль администратора по умолчанию.
        const skipButton = grafanaPage.locator('button:has-text("Skip"), a:has-text("Skip")').first();
        if (await skipButton.count()) {
          await skipButton.click().catch(() => {});
          await grafanaPage.waitForTimeout(500);
        }
        await grafanaPage
          .waitForURL((url) => !url.pathname.startsWith('/login'), { timeout: 15000 })
          .catch(() => {});
        await grafanaPage.waitForTimeout(500);
      }

      for (const scenario of results.scenarios || []) {
        if (!scenario.grafanaUrl) continue;
        const file = `${scenario.id}-grafana.png`;
        const target = path.join(screenshotsDir, file);
        try {
          await grafanaPage.goto(scenario.grafanaUrl, { waitUntil: 'domcontentloaded' });
          await grafanaPage
            .locator('[data-testid^="data-testid Panel header"]')
            .first()
            .waitFor({ state: 'visible', timeout: 25000 });
          await grafanaPage.waitForTimeout(3000);
          await grafanaPage.screenshot({ path: target, fullPage: true });
          captures.push({
            scenarioId: scenario.id,
            type: 'grafana',
            url: scenario.grafanaUrl,
            title: scenario.grafanaTitle || `Grafana (${scenario.id})`,
            file,
            path: target,
          });
          console.log(`[report] Grafana screenshot: ${target}`);
        } catch (err) {
          errors.push(`Grafana ${scenario.grafanaUrl}: ${err.message}`);
        }
      }
      await grafanaContext.close();
    }
  } finally {
    await browser.close();
  }

  return { captures, errors };
}

function screenshotsFor(captures, scenarioId, type) {
  return captures.filter((c) => c.scenarioId === scenarioId && c.type === type);
}

function scenarioStatusLabel(status) {
  return status === 'passed' ? '✅ PASSED' : '❌ FAILED';
}

function buildMarkdown(results, captures, captureErrors) {
  const lines = [];
  lines.push('# Отчёт E2E тестирования Gitea ↔ Jenkins');
  lines.push('');
  lines.push(`- **Дата формирования:** ${formatDate(results.generatedAt)}`);
  lines.push(`- **Идентификатор запуска:** \`${results.runId || '—'}\``);
  lines.push(`- **Gitea:** ${results.giteaUrl || giteaURL}`);
  lines.push(`- **Jenkins:** ${results.jenkinsUrl || jenkinsURL}`);
  lines.push(`- **Grafana:** ${results.grafanaUrl || grafanaURL}`);
  lines.push(`- **Webhook-сервис:** ${results.webhookUrl || '—'}`);
  lines.push('');
  lines.push('## Сводка');
  lines.push('');
  lines.push('| Показатель | Значение |');
  lines.push('|------------|----------|');
  lines.push(`| Всего сценариев | ${results.total} |`);
  lines.push(`| Пройдено | ${results.passed} |`);
  lines.push(`| Провалено | ${results.failed} |`);
  lines.push(`| Результат | ${results.failed === 0 ? '✅ Все сценарии пройдены' : '❌ Есть проваленные сценарии'} |`);
  lines.push('');
  lines.push('| Сценарий | Статус | Длительность | Проверок |');
  lines.push('|----------|--------|--------------|----------|');
  for (const sc of results.scenarios || []) {
    const checksCount = sc.checks?.length || 0;
    lines.push(
      `| [${escapeMarkdownCell(sc.description)}](#${anchorFor(sc.id)}) | ${scenarioStatusLabel(sc.status)} | ${formatDuration(sc.durationMs)} | ${checksCount} |`,
    );
  }
  lines.push('');
  if (captureErrors.length > 0) {
    lines.push('> ⚠️ При формировании скриншотов возникли ошибки:');
    for (const err of captureErrors) lines.push(`> - ${err}`);
    lines.push('');
  }

  for (const sc of results.scenarios || []) {
    const giteaShots = screenshotsFor(captures, sc.id, 'gitea');
    const jenkinsShots = screenshotsFor(captures, sc.id, 'jenkins');
    const grafanaShots = screenshotsFor(captures, sc.id, 'grafana');
    lines.push(`<a id="${anchorFor(sc.id)}"></a>`);
    lines.push('');
    lines.push(`## ${scenarioStatusLabel(sc.status)} — ${sc.id}`);
    lines.push('');
    lines.push(sc.description || '');
    lines.push('');
    lines.push(`- **Статус:** ${scenarioStatusLabel(sc.status)}`);
    lines.push(`- **Длительность:** ${formatDuration(sc.durationMs)}`);
    if (sc.giteaUrl) lines.push(`- **Gitea PR:** ${sc.giteaUrl}`);
    if (sc.jenkinsUrl) lines.push(`- **Jenkins job:** ${sc.jenkinsUrl}`);
    if (sc.grafanaUrl) lines.push(`- **Grafana dashboard:** ${sc.grafanaUrl}`);
    lines.push('');

    if (sc.checks?.length) {
      lines.push('### Проверки');
      lines.push('');
      lines.push('| Проверка | Результат | Ожидаемо | Фактически |');
      lines.push('|----------|-----------|----------|------------|');
      for (const check of sc.checks) {
        lines.push(
          `| ${escapeMarkdownCell(check.name)} | ${check.passed ? '✅' : '❌'} | ${escapeMarkdownCell(check.expected)} | ${escapeMarkdownCell(check.actual)} |`,
        );
      }
      lines.push('');
    }

    if (sc.statuses?.length) {
      lines.push('### Статусы коммита в Gitea');
      lines.push('');
      lines.push('| Context | State | Описание |');
      lines.push('|---------|-------|----------|');
      for (const st of sc.statuses) {
        lines.push(
          `| \`${escapeMarkdownCell(st.context)}\` | \`${escapeMarkdownCell(st.state)}\` | ${escapeMarkdownCell(st.description)} |`,
        );
      }
      lines.push('');
    }

    const comments = uniqueComments(sc.comments);
    if (comments.length > 0) {
      lines.push('### Комментарии в pull request');
      lines.push('');
      for (const comment of comments) {
        const note = comment.count > 1 ? ` (в PR ${comment.count} одинаковых комментария, показан один)` : '';
        lines.push(`Комментарий${note}:`);
        lines.push('');
        lines.push('```text');
        for (const line of comment.body.split(/\r?\n/)) {
          lines.push(line);
        }
        lines.push('```');
        lines.push('');
      }
    }

    if (giteaShots.length || jenkinsShots.length || grafanaShots.length) {
      lines.push('### Скриншоты');
      lines.push('');
      for (const shot of giteaShots) {
        lines.push(`#### Gitea: ${shot.title}`);
        lines.push('');
        lines.push(`![${shot.title}](screenshots/${shot.file})`);
        lines.push('');
      }
      for (const shot of jenkinsShots) {
        lines.push(`#### Jenkins: ${shot.title}`);
        lines.push('');
        lines.push(`![${shot.title}](screenshots/${shot.file})`);
        lines.push('');
      }
      for (const shot of grafanaShots) {
        lines.push(`#### Grafana: ${shot.title}`);
        lines.push('');
        lines.push(`![${shot.title}](screenshots/${shot.file})`);
        lines.push('');
      }
    }
    lines.push('---');
    lines.push('');
  }
  return lines.join('\n');
}

function anchorFor(id) {
  return `scenario-${String(id).toLowerCase().replace(/[^a-z0-9-]+/g, '-')}`;
}

function buildHtml(results, captures, captureErrors) {
  const shotHtml = (shot, altPrefix) => {
    const data = fs.readFileSync(shot.path).toString('base64');
    return `
      <figure class="shot">
        <figcaption>${escapeHtml(altPrefix)}: ${escapeHtml(shot.title)}</figcaption>
        <a href="${escapeHtml(shot.url)}"><img src="data:image/png;base64,${data}" alt="${escapeHtml(shot.title)}"></a>
        <div class="shot-url">${escapeHtml(shot.url)}</div>
      </figure>`;
  };

  const scenarioHtml = (sc) => {
    const giteaShots = screenshotsFor(captures, sc.id, 'gitea');
    const jenkinsShots = screenshotsFor(captures, sc.id, 'jenkins');
    const grafanaShots = screenshotsFor(captures, sc.id, 'grafana');
    const checksRows = (sc.checks || [])
      .map(
        (check) => `<tr>
          <td>${escapeHtml(check.name)}</td>
          <td class="center">${check.passed ? '✅' : '❌'}</td>
          <td>${escapeHtml(check.expected)}</td>
          <td>${escapeHtml(check.actual)}</td>
        </tr>`,
      )
      .join('');
    const statusRows = (sc.statuses || [])
      .map(
        (st) => `<tr>
          <td><code>${escapeHtml(st.context)}</code></td>
          <td><span class="badge ${st.state === 'success' ? 'ok' : st.state === 'failure' ? 'fail' : 'err'}">${escapeHtml(st.state)}</span></td>
          <td>${escapeHtml(st.description)}</td>
        </tr>`,
      )
      .join('');
    const comments = uniqueComments(sc.comments)
      .map((comment) => {
        const suffix = comment.count > 1 ? ` <span class="muted">(в PR ${comment.count} одинаковых комментария)</span>` : '';
        return `<div class="comment"><div class="muted">Комментарий${suffix}</div><pre>${escapeHtml(comment.body)}</pre></div>`;
      })
      .join('');

    return `
    <section class="scenario">
      <h2><span class="badge ${sc.status === 'passed' ? 'ok' : 'fail'}">${sc.status === 'passed' ? 'PASSED' : 'FAILED'}</span> ${escapeHtml(sc.id)}</h2>
      <p class="desc">${escapeHtml(sc.description)}</p>
      <table class="meta">
        <tr><th>Длительность</th><td>${escapeHtml(formatDuration(sc.durationMs))}</td></tr>
        ${sc.giteaUrl ? `<tr><th>Gitea PR</th><td>${escapeHtml(sc.giteaUrl)}</td></tr>` : ''}
        ${sc.jenkinsUrl ? `<tr><th>Jenkins job</th><td>${escapeHtml(sc.jenkinsUrl)}</td></tr>` : ''}
        ${sc.grafanaUrl ? `<tr><th>Grafana dashboard</th><td>${escapeHtml(sc.grafanaUrl)}</td></tr>` : ''}
      </table>
      ${checksRows ? `<h3>Проверки</h3><table class="checks"><thead><tr><th>Проверка</th><th class="center">Результат</th><th>Ожидаемо</th><th>Фактически</th></tr></thead><tbody>${checksRows}</tbody></table>` : ''}
      ${statusRows ? `<h3>Статусы коммита в Gitea</h3><table class="checks"><thead><tr><th>Context</th><th>State</th><th>Описание</th></tr></thead><tbody>${statusRows}</tbody></table>` : ''}
      ${comments ? `<h3>Комментарии в pull request</h3>${comments}` : ''}
      ${giteaShots.length || jenkinsShots.length || grafanaShots.length ? `<h3>Скриншоты</h3>${giteaShots.map((s) => shotHtml(s, 'Gitea')).join('')}${jenkinsShots.map((s) => shotHtml(s, 'Jenkins')).join('')}${grafanaShots.map((s) => shotHtml(s, 'Grafana')).join('')}` : ''}
    </section>`;
  };

  const summaryRows = (results.scenarios || [])
    .map(
      (sc) => `<tr>
        <td>${escapeHtml(sc.description)}</td>
        <td class="center">${sc.status === 'passed' ? '✅ PASSED' : '❌ FAILED'}</td>
        <td>${escapeHtml(formatDuration(sc.durationMs))}</td>
        <td class="center">${sc.checks?.length || 0}</td>
      </tr>`,
    )
    .join('');

  return `<!DOCTYPE html>
<html lang="ru">
<head>
<meta charset="utf-8">
<title>Отчёт E2E тестирования Gitea ↔ Jenkins</title>
<style>
  @page { size: A4; margin: 14mm 12mm 16mm 12mm; }
  * { box-sizing: border-box; }
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Arial, sans-serif; color: #1f2328; font-size: 11px; line-height: 1.45; margin: 0; }
  h1 { font-size: 22px; margin: 0 0 10px; border-bottom: 2px solid #0969da; padding-bottom: 6px; }
  h2 { font-size: 16px; margin: 18px 0 8px; padding-bottom: 4px; border-bottom: 1px solid #d0d7de; page-break-after: avoid; }
  h3 { font-size: 13px; margin: 14px 0 6px; page-break-after: avoid; }
  p { margin: 6px 0; }
  .meta-box { background: #f6f8fa; border: 1px solid #d0d7de; border-radius: 6px; padding: 10px 12px; margin-bottom: 12px; }
  .meta-box div { margin: 2px 0; }
  .desc { background: #f6f8fa; border-left: 3px solid #0969da; padding: 6px 9px; border-radius: 3px; }
  table { border-collapse: collapse; width: 100%; margin: 6px 0 10px; page-break-inside: auto; }
  th, td { border: 1px solid #d0d7de; padding: 4px 6px; vertical-align: top; text-align: left; word-break: break-word; }
  th { background: #f6f8fa; font-weight: 600; }
  tr { page-break-inside: avoid; }
  .center { text-align: center; white-space: nowrap; }
  .muted { color: #59636e; }
  code { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 10px; background: #f6f8fa; padding: 1px 3px; border-radius: 3px; }
  pre { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 10px; white-space: pre-wrap; word-break: break-word; background: #f6f8fa; border: 1px solid #d0d7de; border-radius: 4px; padding: 6px 8px; margin: 4px 0 8px; }
  .badge { display: inline-block; padding: 1px 6px; border-radius: 10px; font-size: 10px; font-weight: 700; color: #fff; }
  .badge.ok { background: #1a7f37; }
  .badge.fail { background: #cf222e; }
  .badge.err { background: #9a6700; }
  .scenario { margin-bottom: 18px; }
  .scenario + .scenario { border-top: 2px solid #d0d7de; padding-top: 14px; }
  .shot { margin: 8px 0 14px; page-break-inside: avoid; }
  .shot figcaption { font-weight: 600; margin-bottom: 4px; }
  .shot img { max-width: 100%; height: auto; border: 1px solid #d0d7de; border-radius: 5px; }
  .shot-url { color: #59636e; font-size: 9px; margin-top: 2px; word-break: break-all; }
  .comment { margin-bottom: 6px; }
  .summary-table td:first-child { width: 55%; }
</style>
</head>
<body>
  <h1>Отчёт E2E тестирования Gitea ↔ Jenkins</h1>
  <div class="meta-box">
    <div><strong>Дата формирования:</strong> ${escapeHtml(formatDate(results.generatedAt))}</div>
    <div><strong>Идентификатор запуска:</strong> ${escapeHtml(results.runId || '—')}</div>
    <div><strong>Gitea:</strong> ${escapeHtml(results.giteaUrl || giteaURL)}</div>
    <div><strong>Jenkins:</strong> ${escapeHtml(results.jenkinsUrl || jenkinsURL)}</div>
    <div><strong>Grafana:</strong> ${escapeHtml(results.grafanaUrl || grafanaURL)}</div>
    <div><strong>Webhook-сервис:</strong> ${escapeHtml(results.webhookUrl || '—')}</div>
  </div>
  <h2>Сводка</h2>
  <table>
    <tr><th>Показатель</th><th>Значение</th></tr>
    <tr><td>Всего сценариев</td><td>${results.total}</td></tr>
    <tr><td>Пройдено</td><td>${results.passed}</td></tr>
    <tr><td>Провалено</td><td>${results.failed}</td></tr>
    <tr><td>Результат</td><td>${results.failed === 0 ? '✅ Все сценарии пройдены' : '❌ Есть проваленные сценарии'}</td></tr>
  </table>
  <table class="summary-table">
    <thead><tr><th>Сценарий</th><th>Статус</th><th>Длительность</th><th>Проверок</th></tr></thead>
    <tbody>${summaryRows}</tbody>
  </table>
  ${captureErrors.length ? `<div class="comment"><strong>Ошибки формирования скриншотов:</strong><pre>${escapeHtml(captureErrors.join('\n'))}</pre></div>` : ''}
  ${(results.scenarios || []).map(scenarioHtml).join('')}
</body>
</html>`;
}

async function writePdf(html) {
  const browser = await chromium.launch({ headless: true });
  try {
    const page = await browser.newPage();
    await page.setContent(html, { waitUntil: 'load' });
    await page.waitForTimeout(300);
    await page.pdf({
      path: pdfPath,
      format: 'A4',
      printBackground: true,
      displayHeaderFooter: true,
      headerTemplate: '<div></div>',
      footerTemplate:
        '<div style="width:100%; font-size:8px; color:#59636e; text-align:center; padding:0 12mm;">Отчёт E2E Gitea ↔ Jenkins · страница <span class="pageNumber"></span> из <span class="totalPages"></span></div>',
      margin: { top: '16mm', bottom: '16mm', left: '12mm', right: '12mm' },
    });
    console.log(`[report] PDF: ${pdfPath}`);
  } finally {
    await browser.close();
  }
}

async function main() {
  const results = readResults();
  fs.mkdirSync(outDir, { recursive: true });
  const { captures, errors } = await captureScreenshots(results);
  const markdown = buildMarkdown(results, captures, errors);
  fs.writeFileSync(markdownPath, markdown, 'utf8');
  console.log(`[report] Markdown: ${markdownPath}`);
  const html = buildHtml(results, captures, errors);
  await writePdf(html);
  if (errors.length > 0) {
    console.error(`[report] ошибок скриншотов: ${errors.length}`);
    process.exitCode = 1;
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
