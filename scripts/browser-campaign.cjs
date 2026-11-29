'use strict';

const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const fs = require('node:fs');
const path = require('node:path');
const { chromium } = require(process.env.UPGRADE_REHEARSAL_PLAYWRIGHT || 'playwright');

const {
  UPGRADE_REHEARSAL_ORIGIN: origin,
  UPGRADE_REHEARSAL_MAINTAINER: maintainer,
  UPGRADE_REHEARSAL_REVIEWER: reviewer,
  UPGRADE_REHEARSAL_CLI: cli,
  UPGRADE_REHEARSAL_LEGACY_CAMPAIGN: legacy,
  UPGRADE_REHEARSAL_CAMPAIGN_FIXTURE: workspace,
  UPGRADE_CAMPAIGN_BROWSER_RESULT: output,
} = process.env;

function fixture(name, source, ref = name) {
  const repo = fs.mkdtempSync(path.join(workspace, 'browser-contract-'));
  fs.mkdirSync(path.join(repo, 'src'));
  fs.writeFileSync(path.join(repo, 'src', 'tax.php'), source);
  fs.writeFileSync(path.join(repo, 'src', 'test.php'), '<?php\nrequire __DIR__."/tax.php";\n');
  const body = execFileSync(cli, ['capture', '-root', repo, '-ref', ref, '-allow', 'src']);
  const { snapshot } = JSON.parse(body);
  return { snapshot, upload: { name: `${name}.json`, mimeType: 'application/json', buffer: body } };
}

async function main() {
  assert.match(origin, /^http:\/\/127\.0\.0\.1:\d+$/);
  assert.match(legacy, /^[a-f0-9]{64}$/);
  const browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE || undefined, headless: true });
  try {
    const page = await browser.newPage({ viewport: { width: 1376, height: 1000 } });
    page.setDefaultTimeout(15000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    const ui = id => page.locator(`#${id}`);
    const change = async (form, endpoint, method = 'POST') => {
      const response = page.waitForResponse(value => new URL(value.url()).pathname === `/api/v1/${endpoint}` && value.request().method() === method);
      await ui(form).locator('button[type=submit],button:not([type])').last().click();
      const result = await response;
      assert.equal(result.status(), 200, (await result.text()).slice(0, 300));
      return result.json();
    };
    await page.goto(origin);
    await ui('token').fill(maintainer);
    await ui('connect').getByRole('button').click();
    await ui('campaign-open').click();
    await ui('campaign-list').locator(`option[value="${legacy}"]`).waitFor({ state: 'attached' });
    await ui('campaign-list').selectOption(legacy);
    await ui('campaign-legacy-details').getByRole('button', { name: '查看原计划及审阅记录' }).waitFor();
    const repositoryFact = (label) => ui('estate-repo-info').getByText(label, {exact: true}).locator('xpath=following-sibling::dd[1]');

    const register = async (name, variants) => {
      if (await ui('estate-registration').getAttribute('open') === null) await ui('estate-registration').locator('summary').click();
      await ui('estate-package').fill(`tax/${name}`);
      await ui('estate-origin').fill(`https://example.invalid/tax/${name}`);
      await ui('estate-version').fill('1.0.0');
      const repo = await change('estate-register', 'estate/repositories');
      const endpoint = `estate/repositories/${repo.repository_id}`;
      await ui('estate-owner-tools').waitFor();
      assert.equal(await repositoryFact('快照记录的修订').textContent(), '待导入');
      if (await ui('estate-owner-tools').getAttribute('open') === null) await ui('estate-owner-tools').locator('summary').click();
      const denied = await page.request.post(`${origin}/api/v1/${endpoint}/snapshots`, {
        headers: { 'Authorization': `Bearer ${reviewer}`, 'Content-Type': 'application/json', 'Idempotency-Key': 'browser-unauthorized-fixture' },
        data: '{invalid JSON must not be read',
      });
      assert.equal(denied.status(), 403);
      for (const field of ['estate-index', 'estate-model', 'estate-export']) await ui(field).fill('src');
      await ui('estate-runners').fill('isolated-local');
      await change('estate-policy', `${endpoint}/policy`, 'PUT');
      for (const [index, version] of variants.entries()) {
        await ui('estate-pin-version').fill(`${index + 1}.0.0`);
        await ui('estate-stage').setChecked(index !== 0);
        await ui('estate-pin-file').setInputFiles(version.upload);
        const current = await change('estate-import', `${endpoint}/snapshots`);
        assert.equal(current.snapshot_id, variants[0].snapshot.sha256);
        assert.equal(current.source_ref, variants[0].snapshot.commit || undefined);
        await ui('notice').getByText(`已导入快照 ${version.snapshot.sha256}`, { exact: true }).waitFor({ state: 'visible' });
      }
      return repo.repository_id;
    };
    const before = fixture('provider-v1', '<?php\nnamespace Tax;\nfunction quote(string $sku): int { return 8; }\n', 'refs/heads/support/1.x');
    const compat = fixture('provider-compatible', '<?php\nnamespace Tax;\nfunction quote(string $sku): int { return 8; }\nfunction quoteCurrent(string $sku): int { return 9; }\n');
    const after = fixture('provider-v2', '<?php\nnamespace Tax;\nfunction quoteCurrent(string $sku): int { return 9; }\n');
    const dynamicCall = 'function registerCheckout(object $service): void { $service->subscribe(); }\n';
    const oldConsumer = fixture('checkout-v1', '<?php\nfunction checkout(): int { return \\Tax\\quote("A42"); }\n' + dynamicCall);
    const newConsumer = fixture('checkout-v2', '<?php\nfunction checkout(): int { return \\Tax\\quoteCurrent("A42"); }\n' + dynamicCall);
    const oldInvoice = fixture('invoice-v1', '<?php\nfunction invoice(): int { return \\Tax\\quote("B42"); }\n', '');
    const newInvoice = fixture('invoice-v2', '<?php\nfunction invoice(): int { return \\Tax\\quoteCurrent("B42"); }\n');
    const provider = await register('provider', [before, compat, after]);
    await ui('estate-catalog').click();
    await ui('estate-catalog-output').getByText(/quote/i).waitFor();
    const consumer = await register('checkout', [oldConsumer, newConsumer]);
    const invoice = await register('invoice', [oldInvoice, newInvoice]);
    for (const width of [1376, 390]) {
      await page.setViewportSize({width, height: 1000});
      await ui('estate-repo').selectOption(provider);
      assert.equal(await repositoryFact('快照记录的分支').textContent(), 'support/1.x');
      assert.equal(await repositoryFact('快照').textContent(), before.snapshot.sha256);
      assert.equal(await repositoryFact('来源').textContent(), 'https://example.invalid/tax/provider');
      for (const label of ['许可索引目录', '模型可读目录', '许可导出目录']) {
        assert.equal(await repositoryFact(label).textContent(), 'src');
      }
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
      if (output) await ui('estate-repo-info').screenshot({path: path.join(path.dirname(output), `repository-${width}.png`)});
      await ui('estate-repo').selectOption(consumer);
      assert.equal(await repositoryFact('快照记录的修订').textContent(), 'checkout-v1');
      await ui('estate-repo').selectOption(invoice);
      assert.equal(await repositoryFact('快照记录的修订').textContent(), '采集时未记录');
    }
    await page.setViewportSize({width: 1376, height: 1000});
    await ui('campaign-create-panel').locator('summary').click();
    await ui('campaign-name').fill('税费契约升级');
    await ui('campaign-contract-set').fill('tax-api-v2');
    await ui('campaign-provider').selectOption(provider);
    await ui('campaign-provider-bridge').fill(compat.snapshot.sha256);
    await ui('campaign-provider-next').fill(after.snapshot.sha256);
    await ui('campaign-provider-test').fill('src/test.php');
    await ui('campaign-consumers').locator('[name=repository]').selectOption(consumer);
    await ui('campaign-consumers').locator('[name=next]').fill(newConsumer.snapshot.sha256);
    await ui('campaign-consumers').locator('[name=test]').fill('src/test.php');
    await ui('campaign-add-consumer').click();
    const second = ui('campaign-consumers').locator('fieldset').last();
    await second.locator('[name=repository]').selectOption(invoice);
    await second.locator('[name=next]').fill(newInvoice.snapshot.sha256);
    await second.locator('[name=test]').fill('src/test.php');
    await ui('campaign-legacy').fill('php:tax\\quote');
    const campaign = await change('campaign-create', 'migration-campaigns');
    const frozen = page.waitForResponse(value => new URL(value.url()).pathname.endsWith(`/${campaign.campaign_id}/freeze`));
    await ui('campaign-freeze').click();
    const response = await frozen;
    assert.equal(response.status(), 200, await response.text());
    const data = await response.json();
    assert.equal(data.waves.length, 3);
    assert.equal(data.impact.unresolved, 1);
    assert.equal(data.impact.unresolved_calls.length, 1);
    const dynamic = data.impact.unresolved_calls[0];
    assert.equal(dynamic.repository, consumer);
    assert.equal(dynamic.callsite.target, 'subscribe');
    assert.equal(dynamic.callsite.confidence, 'unknown');
    assert.equal(dynamic.callsite.location.path, 'src/tax.php');
    assert.equal(dynamic.callsite.location.line, 3);
    const waves = ui('campaign-waves');
    await waves.locator('[data-wave=W1]').getByText('发布兼容契约', {exact: true}).waitFor();
    assert.equal(await waves.locator('[data-wave=W1]').getAttribute('aria-current'), 'step');
    await waves.locator('[data-wave=W2]').getByText('消费仓可并行准备补丁并独立审阅', {exact: true}).waitFor();
    await waves.locator('[data-wave=W2]').getByText('W1 的所有仓库均已登记采纳回执', {exact: true}).waitFor();
    await waves.locator('[data-wave=W3]').getByText('关闭兼容窗口', {exact: true}).waitFor();
    await waves.locator('[data-wave=W3]').getByText('W2 的所有仓库均已登记采纳回执', {exact: true}).waitFor();
    await page.getByText('策略对比与调用影响', { exact: true }).click();
    const contract = ui('campaign-impact').getByText(/php:tax\\quote · 2 处调用/i);
    await contract.press('Enter');
    const affected = contract.locator('xpath=..');
    await affected.getByText(/tax\/checkout/i).waitFor();
    await affected.getByText(/tax\/invoice/i).waitFor();
    await ui('campaign-change-repo').selectOption(provider);
    const base = `migration-campaigns/${campaign.campaign_id}`;
    const candidate = await change('campaign-generate', `${base}/candidates`);
    assert.equal(candidate.state, 'ready');
    await ui('campaign-diff').getByText('建议补丁', {exact: true}).waitFor();
    await ui('campaign-diff').getByText('冻结快照差异', {exact: true}).waitFor();
    await ui('campaign-diff').getByText('确定性规则选中', {exact: true}).waitFor();
    const other = await browser.newPage({viewport: {width: 390, height: 850}});
    other.setDefaultTimeout(15000);
    other.on('pageerror', error => errors.push(error.message));
    await other.goto(origin);
    await other.locator('#token').fill(reviewer);
    await other.locator('#connect button').press('Enter');
    const openCampaign = other.locator('#campaign-open');
    await openCampaign.waitFor({state: 'visible'});
    await openCampaign.press('Enter');
    await other.locator(`#campaign-list option[value="${campaign.campaign_id}"]`).waitFor({state: 'attached'});
    await other.locator('#campaign-list').selectOption(campaign.campaign_id);
    await other.locator('#campaign-waves [data-wave=W3]').getByText('W2 的所有仓库均已登记采纳回执', {exact: true}).waitFor();
    assert.equal(await other.locator('#campaign-wave-plan').evaluate(table => table.scrollWidth <= table.parentElement.clientWidth + 1), true);
    await other.getByText('策略对比与调用影响', {exact: true}).press('Enter');
    const dynamicHeading = other.getByText('待人工确认的动态调用', {exact: true});
    await dynamicHeading.press('Enter');
    const dynamicRow = dynamicHeading.locator('xpath=..').getByRole('listitem');
    await dynamicRow.getByText('src/tax.php:3', {exact: true}).waitFor();
    await dynamicRow.getByText('subscribe', {exact: true}).waitFor();
    await dynamicRow.getByText(dynamic.callsite.reason, {exact: true}).waitFor();
    if (output) await dynamicHeading.locator('xpath=..').screenshot({path: path.join(path.dirname(output), 'dynamic-call-390.png')});
    await other.locator('#campaign-candidate-id').fill(candidate.candidate_id);
    await other.locator('#campaign-find-candidate button').press('Enter');
    await other.locator('#campaign-hunks button').first().press('Enter');
    await other.locator('#campaign-diff .patch-added').filter({hasText: /quoteCurrent/}).waitFor();
    assert.equal(await other.locator('#campaign-diff h4').evaluate(element => element === document.activeElement), true);
    const firstHunk = candidate.hunks[0];
    await other.locator('#campaign-diff').getByLabel('审阅理由', {exact: true}).fill('确认与兼容快照一致');
    const [decision] = await Promise.all([
      other.waitForResponse(value => new URL(value.url()).pathname.endsWith(`/hunks/${firstHunk.hunk_id}`)),
      other.locator('#campaign-diff form button').press('Enter'),
    ]);
    assert.equal(decision.status(), 200, await decision.text());
    const stored = await decision.json();
    assert.equal(stored.hunks.find(item => item.hunk_id === firstHunk.hunk_id).decision, 'accept');
    await other.locator('#campaign-diff').getByText('已批准', {exact: true}).waitFor();
    await other.locator('#campaign-diff').getByLabel('审阅决定', {exact: true}).selectOption('reset');
    await other.locator('#campaign-diff').getByLabel('审阅理由', {exact: true}).fill('撤回这一块的批准，等待重审');
    const [reset] = await Promise.all([
      other.waitForResponse(value => new URL(value.url()).pathname.endsWith(`/hunks/${firstHunk.hunk_id}`)),
      other.locator('#campaign-diff form button').press('Enter'),
    ]);
    assert.equal(reset.status(), 200, await reset.text());
    const resetCandidate = await reset.json();
    assert.equal(resetCandidate.candidate_hash, candidate.candidate_hash);
    assert.equal(resetCandidate.revision, stored.revision + 1);
    assert.deepEqual(resetCandidate.hunks.filter(item => item.decision === 'accept'), []);
    await other.locator('#campaign-diff').getByText('待审阅', {exact: true}).waitFor();
    const [readback] = await Promise.all([
      other.waitForResponse(value => new URL(value.url()).pathname.endsWith(`/${base}/candidates/${candidate.candidate_id}`) && value.request().method() === 'GET'),
      other.locator('#campaign-find-candidate button').press('Enter'),
    ]);
    assert.equal(readback.status(), 200, await readback.text());
    assert.equal((await readback.json()).hunks.find(item => item.hunk_id === firstHunk.hunk_id).decision, 'reset');
    await other.locator('#campaign-diff').getByText('撤回这一块的批准，等待重审', {exact: true}).waitFor();
    if (output) await other.locator('#campaign-diff').screenshot({path: path.join(path.dirname(output), 'hunk-reset-390.png')});
    for (const width of [390, 320]) {
      await other.setViewportSize({ width, height: 850 });
      assert.ok(await other.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
      assert.equal(await other.locator('.patch-row').first().evaluate(row => getComputedStyle(row).gridTemplateColumns.trim().split(' ').length), 1);
    }
    assert.equal(await page.locator('.patch-row').first().evaluate(row => getComputedStyle(row).gridTemplateColumns.trim().split(' ').length), 2);
    assert.deepEqual(errors, []);
    fs.writeFileSync(output, JSON.stringify({ browser: browser.version(), mobile_width: 390, legacy_campaign: legacy, new_campaign: data.campaign_id,
      revision: data.campaign_rev, waves: data.waves.map(wave => wave.wave_id), scope_rejected_before_decode: true,
      repository_current_pin: {branch: 'support/1.x', snapshot: before.snapshot.sha256, allowed_path: 'src', widths: [1376, 390]},
      consumer_edges: [consumer, invoice], dynamic_call: dynamic, selected_candidate: candidate.candidate_id,
      approved_then_reset_hunk: firstHunk.hunk_id, candidate_hash: resetCandidate.candidate_hash, accepted_after_reset: [],
      mobile_widths: [390, 320], page_errors: errors }, null, 2));
  } finally {
    await browser.close();
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
