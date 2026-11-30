'use strict';

const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const { chromium } = require(process.env.UPGRADE_REHEARSAL_PLAYWRIGHT || 'playwright');
const fixture = JSON.parse(readFileSync(0, 'utf8'));

async function useKey(page, control, key) {
  await control.waitFor();
  for (let index = 0; index < 100; index++) {
    if (await control.evaluate(element => element === document.activeElement)) {
      if (key) await page.keyboard.press(key);
      return;
    }
    await page.keyboard.press('Tab');
  }
  assert.fail('The action could not be reached by Tab.');
}

function outcome(page, path, action, method) {
  const found = page.waitForResponse(response => new URL(response.url()).pathname.endsWith(path)
    && response.request().method() === method);
  return Promise.all([found, action()]).then(async ([response]) => {
    assert.equal(response.status(), 200, await response.text());
    return response.json();
  });
}

async function selectCampaign(page) {
  await page.locator('#token').fill(fixture.token);
  await useKey(page, page.locator('#connect button'), 'Enter');
  await useKey(page, page.locator('#campaign-open'), 'Enter');
  const campaigns = page.locator('#campaign-list');
  await campaigns.locator(`option[value="${fixture.campaign}"]`).waitFor({ state: 'attached' });
  await campaigns.selectOption(fixture.campaign);
  await page.locator('#campaign-waves [aria-current=step]').waitFor();
}

async function enterCampaign(browser, width) {
  const page = await browser.newPage({ viewport: { width, height: 850 }, acceptDownloads: true });
  page.setDefaultTimeout(10000);
  await page.goto(fixture.origin);
  await selectCampaign(page);
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  return page;
}

async function readByID(page, kind, id, endpoint) {
  await page.locator(`#campaign-${kind}-id`).fill(id);
  return outcome(page, `/${endpoint}/${id}`, () =>
    useKey(page, page.locator(`#campaign-find-${kind} button`), 'Enter'), 'GET');
}

async function capture(page, label) {
  await page.screenshot({ path: join(fixture.evidence, `${label}-${page.viewportSize().width}.png`), fullPage: true });
}

async function inspectMatrix(browser) {
  const { matrix } = fixture;
  const failed = matrix.pairs.find(pair => matrix.failed_pairs.includes(pair.pair_id));
  const latest = failed.evidence.at(-1);
  const widths = [];
  for (const width of [1376, 390]) {
    const page = await enterCampaign(browser, width);
    const sameWave = page.locator(`#campaign-waves [data-wave="${matrix.wave_id}"]`);
    assert.equal(await sameWave.getAttribute('aria-current'), 'step');
    assert.equal((await readByID(page, 'rehearsal', matrix.rehearsal_id, 'rehearsals')).matrix_id, matrix.matrix_id);
    const failedRow = page.locator('#campaign-pairs .failed-pair');
    await failedRow.getByText(failed.combination, { exact: true }).waitFor();
    assert.equal(await failedRow.count(), 1);
    await useKey(page, failedRow.locator('td > details > summary'), 'Enter');
    await failedRow.getByText(latest.evidence_sha256, { exact: true }).waitFor();
    const excerpt = failedRow.locator('details[open] > .campaign-excerpt');
    assert.equal(await excerpt.textContent(), latest.response_excerpt);
    await useKey(page, failedRow.getByRole('button', { name: '定位失败输出' }), 'Enter');
    const firstLine = latest.response_excerpt.split('\n').findIndex(line => line.trim()) + 1;
    assert.equal(await excerpt.locator(`[data-line="${firstLine}"]`).evaluate(line => line === document.activeElement), true);
    await capture(page, 'failed-matrix-evidence');
    await useKey(page, failedRow.getByRole('button', { name: `返回波次 ${matrix.wave_id}` }), 'Enter');
    assert.equal(await sameWave.evaluate(row => row === document.activeElement), true);
    await capture(page, 'returned-to-same-wave');
    widths.push(width);
  }
  return { matrix_id: matrix.matrix_id, wave_id: matrix.wave_id, pair_id: failed.pair_id, evidence: latest.evidence_sha256, widths };
}

async function inspectSchedule(browser) {
  const desktop = await enterCampaign(browser, 1376);
  const date = new Date(fixture.close_after);
  const localInput = new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
  await desktop.locator('#campaign-close-after').fill(localInput);
  const updated = await outcome(desktop, `/${fixture.campaign}/schedule`, () =>
    useKey(desktop, desktop.getByRole('button', {name: '保存兼容期'}), 'Enter'), 'POST');
  assert.equal(new Date(updated.close_compatibility_after).getTime(), date.getTime());
  const phone = await enterCampaign(browser, 390);
  for (const page of [desktop, phone]) {
    const wave = id => page.locator(`#campaign-waves [data-wave="${id}"]`);
    const repo = id => wave('W2').locator(`[data-repository="${id}"]`);
    await repo(fixture.php).filter({hasText: /已采纳/}).waitFor();
    const pending = repo(fixture.go).filter({hasText: /待采纳回执/});
    await pending.waitFor();
    const blocker = (await pending.textContent()).replace(/ · 待采纳回执$/, '');
    await wave('W3').getByText(`当前阻塞仓库 ${blocker}`, {exact: true}).waitFor();
    await wave('W3').getByText('复核所有消费仓已移除旧契约调用', {exact: true}).waitFor();
    await wave('W3').getByText(/关闭时间不得早于/).waitFor();
    await page.waitForFunction(expected => document.getElementById('campaign-close-after').value === expected, localInput);
    await page.locator('#campaign-wave-plan').screenshot({path: join(fixture.evidence, `compatibility-plan-${page.viewportSize().width}.png`)});
  }
  return {campaign_rev: updated.campaign_rev, close_after: updated.close_compatibility_after, adopted: fixture.php, blocking: fixture.go};
}

async function inspectUsage(browser) {
  const widths = [];
  for (const width of [1376, 390]) {
    const page = await enterCampaign(browser, width);
    const candidate = await readByID(page, 'candidate', fixture.metered, 'candidates');
    const diff = page.locator('#campaign-diff');
    await diff.getByText('冻结快照差异', { exact: true }).waitFor();
    await diff.getByText(`本地模型${candidate.hunks[0].suggested ? '选中' : '未选中'}`, { exact: true }).waitFor();
    const usage = page.locator('#campaign-model-usage');
    await usage.getByText('实时推理', { exact: true }).waitFor();
    await usage.getByText('模型服务返回的 token', { exact: true }).waitFor();
    await usage.getByText('0 token', { exact: true }).waitFor();
    await usage.getByText('12 token', { exact: true }).waitFor();
    const link = page.locator('#campaign-linked-rehearsal button');
    assert.equal(await link.count(), 0);
    const matrix = await readByID(page, 'rehearsal', fixture.matrix.rehearsal_id, 'rehearsals');
    const pair = matrix.pairs.find(item => item.provider.repository_id === candidate.repository_id
      && item.provider.snapshot_id === candidate.target_snapshot);
    const row = page.locator('#campaign-pairs').locator(`[data-pair="${pair.pair_id}"]`);
    const summary = row.locator('td > details > summary');
    await useKey(page, link, 'Enter');
    assert.equal(await summary.evaluate(el => el === document.activeElement), true);
    await row.getByText(matrix.rehearsal_id, { exact: true }).waitFor();
    await row.getByText(pair.pair_id, { exact: true }).waitFor();
    const attempts = await row.locator('td > details > details').evaluateAll(items => items.map(item => ({
      open: item.open, evidence: item.querySelector('dd:last-child')?.textContent,
    })));
    assert.deepEqual(attempts.at(-1), { open: true, evidence: pair.evidence.at(-1).evidence_sha256 },
      `Latest execution should open at ${width}px: ${JSON.stringify(attempts)}`);
    await row.getByText(pair.evidence.at(-1).evidence_sha256, { exact: true }).waitFor();
    await capture(page, 'metered-linked-evidence');

    await readByID(page, 'candidate', fixture.unmetered, 'candidates');
    await usage.getByText('模型服务未返回 token，用量未知', { exact: true }).waitFor();
    assert.equal(await usage.getByText(/^[0-9]+ token$/).count(), 0);
    await capture(page, 'unmetered-usage');
    widths.push(width);
    await page.close();
  }
  return { widths, rehearsal_id: fixture.matrix.rehearsal_id, matrix_id: fixture.matrix.matrix_id, provider_zero_readback: true,
    partial_provider_usage_hidden: true };
}

async function expectAdoption(page, label) {
  await page.locator('#campaign-bundle-state').getByText('已导出', { exact: true }).waitFor();
  await page.locator('#campaign-bundle-state').getByText(label, { exact: true }).waitFor();
}

async function exportBundle(browser) {
  const page = await enterCampaign(browser, 1376);
  await readByID(page, 'candidate', fixture.candidate, 'candidates');
  await readByID(page, 'rehearsal', fixture.rehearsal, 'rehearsals');
  const receipt = await outcome(page, `/${fixture.campaign}/bundles`, () =>
    useKey(page, page.locator('#campaign-export-bundle'), 'Enter'), 'POST');
  assert.equal(receipt.state, 'ready');
  assert.ok(receipt.patch && receipt.bundle_hash);
  await expectAdoption(page, '待采纳');
  await capture(page, 'export-pending');
  return receipt;
}

async function adoptBundle(browser) {
  const phone = await enterCampaign(browser, 390);
  const desktop = await enterCampaign(browser, 1376);
  for (const page of [desktop, phone]) {
    const pending = await readByID(page, 'bundle', fixture.bundle, 'bundles');
    assert.equal(pending.state, 'ready');
    assert.equal(Boolean(pending.adoption_ref), false);
    await expectAdoption(page, '待采纳');
    await capture(page, 'before-adoption');
  }
  await phone.locator('#campaign-adoption-ref').fill(fixture.commit);
  await phone.locator('#campaign-observed').fill(fixture.snapshot);
  const receipt = await outcome(phone, `/${fixture.bundle}/adopt`, () =>
    useKey(phone, phone.locator('#campaign-adopt button'), 'Enter'), 'POST');
  assert.equal(receipt.state, 'adopted');
  assert.equal(receipt.adoption_ref, fixture.commit);
  const readback = await readByID(desktop, 'bundle', fixture.bundle, 'bundles');
  assert.equal(readback.bundle_id, receipt.bundle_id);
  assert.equal(readback.adoption_ref, receipt.adoption_ref);
  for (const page of [desktop, phone]) {
    await expectAdoption(page, '已采纳');
    await page.getByRole('button', { name: `复制实际采纳提交 ${fixture.commit}` }).waitFor();
    await capture(page, 'adopted');
  }
  return readback;
}

async function inspectPlatform(browser) {
  for (const width of [1376, 390]) {
    const page = await enterCampaign(browser, width);
    await page.locator('#estate-repo').selectOption(fixture.repository);
    const binding = page.locator('#estate-github');
    await binding.locator('summary').click();
    await binding.getByText('已授权', {exact: true}).waitFor();
    await binding.getByText('main', {exact: true}).waitFor();
    await readByID(page, 'bundle', fixture.bundle, 'bundles');
    const platform = page.locator('#campaign-platform');
    await platform.getByText('等待当前提交的检查', {exact: true}).waitFor();
    assert.equal(await platform.getByRole('link', {name: '#1 · 草稿'}).getAttribute('href'), 'https://github.com/prd-fixture/provider/pull/1');
    await platform.getByText(fixture.head, {exact: true}).waitFor();
    await platform.getByText(fixture.branch, {exact: true}).waitFor();
    assert.equal(await page.locator('#campaign-adopt').isVisible(), false);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await capture(page, 'platform-draft');
    await page.close();
  }
  return {widths:[1376,390], binding:'active', draft:1, head:fixture.head};
}

async function main() {
  assert.match(fixture.origin, /^http:\/\/127\.0\.0\.1:\d+$/);
  const browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE || undefined });
  try {
    const stages = { matrix: inspectMatrix, schedule: inspectSchedule, usage: inspectUsage, export: exportBundle, adopt: adoptBundle, platform: inspectPlatform };
    const result = await stages[fixture.stage](browser);
    if (fixture.stage === 'matrix' && process.env.V3_QA_DIR) {
      const {checkWorkbench} = require(join(process.env.V3_QA_DIR, 'workbench-qa.cjs'));
      await checkWorkbench(chromium, browser, {
        project: 'upgrade-agent', output: join(fixture.evidence, 'workbench'),
        target: new URL(fixture.origin).href, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE,
        content: '#campaign-waves [aria-current=step]', control: '#campaign-list', prepare: selectCampaign,
        milestones: ['navigation', 'maintainer credential entry', 'campaign selected', 'current wave visible'],
      });
    }
    process.stdout.write(JSON.stringify(result) + '\n');
  } finally {
    await browser.close();
  }
}

main().catch(error => { console.error(String(error.stack || error).replaceAll(fixture.token, '[REDACTED]')); process.exitCode = 1; });
