'use strict';

let estateRepos = [];
let estateCampaign, estateCandidate, estateRehearsal, estateBundle;
let githubBinding, githubDelivery;
let bindingRequest = 0, deliveryRequest = 0;
const reviewPositions = new Map();
let reviewRequest = 0, rehearsalRequest = 0;

const estateEndpoint = 'estate/repositories';
const campaignEndpoint = 'migration-campaigns';
const campaignPath = () => campaignEndpoint + '/' + estateCampaign.campaign_id;
const estateRepo = (id) => estateRepos.find(repo => repo.repository_id === id);
const repoLabel = (id) => {
  const repo = estateRepo(id);
  return repo ? `${repo.package} · ${repo.version} · ${new URL(repo.origin).pathname.slice(1)}` : id.slice(0, 12);
};
const activeCampaignWave = () => estateCampaign?.waves?.[estateCampaign.active_wave];
const campaignStates = {pending: '待授权或导入', indexed: '已索引', inventory: '盘点中', frozen: '已冻结', partial: '部分采纳', delivered: '已交付',
  queued: '排队中', running: '执行中', passed: '通过', blocked: '未通过', ready: '可使用', adopted: '已采纳',
  failed: '失败', rejected: '已拒绝', 'dependency-unavailable': '依赖不可用', timeout: '超时', unavailable: '环境不可用', cancelled: '取消',
  legacy: '单仓历史活动', drifted: '基线已变更', complete: '已完成', incomplete: '输出不完整',
  malformed: '响应格式有误', 'provider-error': '模型服务报错'};
const campaignLabel = (key) => campaignStates[key] || key;

function campaignElement(tag, value, className) {
  const node = document.createElement(tag);
  if (value !== undefined) node.textContent = value;
  if (className) node.className = className;
  return node;
}

function campaignFacts(list, pairs) {
  list.replaceChildren();
  for (const [label, value] of pairs) {
    const detail = campaignElement('dd');
    detail.append(value instanceof Node ? value : document.createTextNode(value || '—'));
    list.append(campaignElement('dt', label), detail);
  }
  return list;
}

function campaignButton(label, action, className = 'secondary') {
  const button = campaignElement('button', label, className);
  button.type = 'button';
  button.addEventListener('click', async () => {
    notice('');
    try { await action(); } catch (error) { notice(error.message, true); }
  });
  return button;
}

function refillOptions(select, entries, placeholder, preferred = select.value) {
  select.replaceChildren(new Option(placeholder, ''), ...entries.map(([value, title]) => new Option(title, value)));
  select.value = entries.some(([key]) => key === preferred) ? preferred : '';
}

function resetCampaignWorkspace() {
  reviewRequest++;
  rehearsalRequest++;
  reviewPositions.clear();
  estateRepos = [];
  estateCampaign = estateCandidate = estateRehearsal = estateBundle = undefined;
  bindingRequest++;
  deliveryRequest++;
  githubBinding = githubDelivery = undefined;
  field('estate-github').hidden = field('campaign-platform').hidden = true;
  field('campaign-workbench').hidden = true;
  field('campaign-open').setAttribute('aria-expanded', 'false');
  field('campaign-detail').hidden = true;
  field('estate-catalog-panel').hidden = true;
  field('campaign-consumers').replaceChildren();
  for (const id of ['estate-repo-info', 'estate-catalog-output', 'campaign-state', 'campaign-matrix-state', 'campaign-bundle-state', 'campaign-model-status']) text(id, '');
  field('campaign-model-usage').hidden = true;
  field('campaign-model-usage').replaceChildren();
  field('campaign-review').hidden = true;
  for (const id of ['campaign-impact', 'campaign-hunks', 'campaign-diff', 'campaign-pairs', 'campaign-waves', 'campaign-linked-rehearsal']) field(id).replaceChildren();
  for (const id of ['estate-register', 'estate-policy', 'estate-import', 'campaign-create', 'campaign-schedule', 'campaign-legacy-import', 'campaign-find-candidate', 'campaign-find-rehearsal', 'campaign-find-bundle', 'campaign-rebase', 'campaign-adopt']) field(id).reset();
}

function makeCampaignCells(...values) {
  const row = document.createElement('tr');
  for (const value of values) {
    const cell = document.createElement('td');
    cell.append(value instanceof Node ? value : document.createTextNode(value));
    row.append(cell);
  }
  return row;
}

function selectRepository() {
  const repo = estateRepo(value('estate-repo'));
  loadGithubBinding(repo).catch(error => notice(error.message, true));
  field('estate-owner-tools').hidden = !repo || !can('maintainer') || repo.owner !== workspace.actor;
  field('estate-catalog').disabled = !repo?.snapshot_id;
  field('estate-catalog-panel').hidden = true;
  const source = repo?.source_ref;
  const sourcePair = source?.startsWith('refs/heads/')
    ? ['快照记录的分支', source.slice('refs/heads/'.length)]
    : ['快照记录的修订', source || (repo?.snapshot_id ? '采集时未记录' : '待导入')];
  campaignFacts(field('estate-repo-info'), repo ? [
    ['来源', repo.origin], ['负责人', repo.owner], ['版本', repo.version], ['快照', repo.snapshot_id],
    sourcePair, ['状态', campaignLabel(repo.state)],
    ['许可索引目录', repo.policy.allowed_paths?.join('、')], ['模型可读目录', repo.policy.model_paths?.join('、')],
    ['许可导出目录', repo.policy.export_paths?.join('、')],
  ] : []);
  if (!repo) return;
  for (const [id, key] of [['estate-index', 'allowed_paths'], ['estate-model', 'model_paths'], ['estate-export', 'export_paths'], ['estate-runners', 'runner_profiles']]) {
    field(id).value = (repo.policy[key] || []).join(', ');
  }
  field('estate-pin-version').value = repo.version;
}

const githubPath = repo => `${estateEndpoint}/${repo}/github`;
const platformPath = bundle => `${campaignPath()}/bundles/${bundle.bundle_id}/platform`;
const githubStates = {
  active: '已授权', unavailable: '校验失败', revoked: '已撤销', preview: '待确认',
  awaiting_ci: '等待当前提交的检查', ci_failed: '当前提交检查失败', ci_passed: '当前提交检查通过',
  closed: 'PR 已关闭', baseline_drifted: '目标分支已变化，请重新演练',
  head_differs: '当前提交与获批内容不同', merge_unverified: '合并待核验',
  merge_verified: '合并已核验，待登记', adopted: '已采纳', authorization_required: '需要重新授权',
  external_uncertain: '响应未确认，可通过原分支重试', platform_conflict: '平台记录与交付不一致',
  blocked_prior_delivery: '之前波次需要重新核验',
};
const githubLabel = state => githubStates[state] || state;

async function loadGithubBinding(repo) {
  const request = ++bindingRequest;
  githubBinding = undefined;
  const panel = field('estate-github');
  panel.hidden = !repo || new URL(repo.origin).host !== 'github.com';
  if (panel.hidden) return;
  campaignFacts(field('estate-github-state'), []);
  field('estate-github-form').hidden = true;
  const item = await api(githubPath(repo.repository_id)).catch(error => {
    if (error.status !== 404) throw error;
  });
  if (request !== bindingRequest) return;
  githubBinding = item;
  campaignFacts(field('estate-github-state'), [['状态', item ? githubLabel(item.state) : '尚未授权'],
    ['目标分支', item?.target_branch], ['校验时间', item?.validated_at]]);
  field('estate-github-install').value = item?.installation_id || '';
  field('estate-github-base').value = item?.target_branch || 'main';
  field('estate-github-checks').value = (item?.required_checks || []).map(item =>
    [item.kind, item.name, item.app_id].filter(Boolean).join(':')).join('\n');
  field('estate-github-revoke').hidden = !item || item.state === 'revoked';
  field('estate-github-form').hidden = !can('maintainer') || repo.owner !== workspace.actor;
}

handle('estate-github-form', 'submit', async () => {
  const repo = estateRepo(value('estate-repo'));
  const [owner, name] = new URL(repo.origin).pathname.replace(/\.git$/, '').slice(1).split('/');
  const required_checks = value('estate-github-checks').split('\n').map(line => line.trim()).filter(Boolean).map(line => {
    const match = /^(check|status):([^:]+?)(?::(\d+))?$/.exec(line);
    if (!match) throw new Error('必需检查格式为 check:名称 或 status:名称，可在检查名称后附加应用编号。');
    const check = {kind: match[1], name: match[2]};
    if (match[3]) check.app_id = Number(match[3]);
    return check;
  });
  await api(githubPath(repo.repository_id), {owner, name, required_checks, installation_id: Number(value('estate-github-install')),
    target_branch: value('estate-github-base'), expected_revision: githubBinding?.revision || 0}, undefined, 'PUT');
  if (value('estate-repo') === repo.repository_id) await loadGithubBinding(repo);
});

handle('estate-github-revoke', 'click', async () => {
  const repo = estateRepo(value('estate-repo'));
  await api(githubPath(repo.repository_id) + '/revoke', {expected_revision: githubBinding.revision});
  if (value('estate-repo') === repo.repository_id) await loadGithubBinding(repo);
});

function showGithubDelivery(item) {
  githubDelivery = item;
  let link;
  if (item?.pr_url && /^https:\/\/github\.com\//.test(item.pr_url)) {
    link = campaignElement('a', `#${item.pr_number}${item.draft ? ' · 草稿' : ''}`);
    link.href = item.pr_url;
    link.target = '_blank';
    link.rel = 'noopener';
  }
  const isOwner = can('maintainer') && estateBundle?.owner === workspace.actor;
  campaignFacts(field('campaign-platform-state'), item ? [['状态', githubLabel(item.state)], ['PR', link],
    ['目标分支', item.repository.target_branch], ['基线提交', item.base_sha], ['草稿分支', item.branch],
    ['变更路径', item.changed_paths.join('、')], ['当前头提交', item.head_sha], ['合并提交', item.merge_sha],
    ['检查', (item.checks || []).map(check => `${check.name} · ${({success:'通过', failed:'失败', pending:'等待'})[check.result] || check.result}`).join('、')],
    ['最后核验', item.checked_at]] : []);
  field('campaign-platform-preview').hidden = !isOwner || !!item;
  field('campaign-platform-draft').hidden = !isOwner || !['preview', 'external_uncertain', 'blocked_prior_delivery'].includes(item?.state) || !!item?.pr_number;
  field('campaign-platform-sync').hidden = !item || item.state === 'preview';
  field('campaign-platform-adopt').hidden = !isOwner || item?.state !== 'merge_verified';
}

async function loadGithubDelivery(bundle) {
  const request = ++deliveryRequest;
  githubDelivery = undefined;
  field('campaign-platform').hidden = true;
  if (!bundle?.bundle_hash) return;
  const binding = await api(githubPath(bundle.repository_id)).catch(error => {
    if (error.status !== 404) throw error;
  });
  if (request !== deliveryRequest || !binding) return;
  field('campaign-adopt').hidden = true;
  const item = await api(platformPath(bundle)).catch(error => {
    if (error.status !== 404) throw error;
  });
  if (request !== deliveryRequest) return;
  field('campaign-platform').hidden = false;
  showGithubDelivery(item);
  if (!item && binding.state !== 'active') {
    campaignFacts(field('campaign-platform-state'), [['仓库授权', githubLabel(binding.state)]]);
    field('campaign-platform-preview').hidden = true;
  }
}

for (const action of ['preview', 'draft', 'sync', 'adopt']) {
  handle('campaign-platform-' + action, 'click', async () => {
    const bundle = estateBundle;
    const path = platformPath(bundle);
    const item = await api(path + '/' + action, action === 'preview' ? undefined :
      action === 'draft' ? {operation_id: githubDelivery.operation_id} : {});
    if (estateBundle?.bundle_id !== bundle.bundle_id) return;
    if (action === 'adopt' && item.state === 'adopted') {
      await refreshCampaignWorkspace(undefined, estateCampaign.campaign_id);
      renderEstateBundle(await api(path.slice(0, -'/platform'.length)));
    } else showGithubDelivery(item);
  });
}

async function refreshCampaignWorkspace(preferredRepo, preferredCampaign) {
  const [repos, campaigns] = await Promise.all([api(estateEndpoint), api(campaignEndpoint)]);
  estateRepos = repos;
  const all = repos.map(repo => [repo.repository_id, repoLabel(repo.repository_id)]);
  const indexed = all.filter(([id]) => estateRepo(id).snapshot_id);
  refillOptions(field('estate-repo'), all, '选择仓库', preferredRepo);
  refillOptions(field('campaign-provider'), indexed, '选择提供方');
  for (const select of field('campaign-consumers').querySelectorAll('select[name=repository]')) refillOptions(select, indexed, '选择消费方');
  const available = campaigns.map(c => [c.campaign_id, `${c.name} · ${campaignLabel(c.state)}`]);
  refillOptions(field('campaign-list'), available, '选择活动', preferredCampaign);
  field('estate-registration').hidden = field('campaign-create-panel').hidden = field('campaign-legacy-panel').hidden = !can('maintainer');
  if (!field('campaign-consumers').children.length) addCampaignConsumer();
  selectRepository();
  const current = value('campaign-list');
  if (current) renderCampaign(await api(campaignEndpoint + '/' + current));
}

function addCampaignConsumer() {
  const section = field('campaign-consumer-template').content.cloneNode(true);
  const select = section.querySelector('select[name=repository]');
  refillOptions(select, estateRepos.filter(repo => repo.snapshot_id).map(repo => [repo.repository_id, repoLabel(repo.repository_id)]), '选择消费方');
  const container = field('campaign-consumers');
  select.addEventListener('change', () => { select.closest('fieldset').querySelector('input[name=old]').value = estateRepo(select.value)?.snapshot_id || ''; });
  section.querySelector('.remove-consumer').addEventListener('click', evt => {
    if (container.children.length > 1) evt.currentTarget.closest('fieldset').remove();
  });
  container.append(section);
}

function renderCampaign(campaign) {
  if (campaign.campaign_id !== estateCampaign?.campaign_id || campaign.active_wave !== estateCampaign?.active_wave) {
    reviewRequest++;
    rehearsalRequest++;
    estateCandidate = undefined;
    renderEstateRehearsal(undefined);
    renderEstateBundle(undefined);
  }
  estateCampaign = campaign;
  if (!estateCandidate || campaign.impact_restricted) renderEstateCandidate(undefined);
  field('campaign-detail').hidden = false;
  const wave = activeCampaignWave();
  text('campaign-state', `${campaign.name} · ${campaignLabel(campaign.state)} · 修订 ${campaign.campaign_rev}${wave ? ' · 当前 ' + wave.wave_id : ''}`);
  const compatibility = ['dual-version', 'expand-contract'].includes(campaign.strategy);
  const closeAfter = campaign.close_compatibility_after && new Date(campaign.close_compatibility_after);
  const dateLabel = closeAfter && closeAfter.toLocaleString('zh-CN', {hour12: false, timeZoneName: 'short'});
  field('campaign-window').hidden = !compatibility;
  text('campaign-window', closeAfter ? `兼容期最早结束于 ${dateLabel}` : '兼容期未设最早结束时间');
  field('campaign-schedule').hidden = !compatibility || !can('maintainer') || campaign.state === 'delivered' || campaign.impact_restricted;
  field('campaign-close-after').value = closeAfter
    ? new Date(closeAfter.getTime() - closeAfter.getTimezoneOffset() * 60000).toISOString().slice(0, 16) : '';
  field('campaign-freeze').hidden = !can('maintainer') || campaign.state !== 'inventory';
  field('campaign-actions').hidden = campaign.state === 'inventory' || campaign.state === 'legacy';
  const legacy = field('campaign-legacy-details');
  legacy.hidden = !campaign.legacy_plan;
  legacy.replaceChildren();
  if (campaign.legacy_plan) {
    const open = document.createElement('button');
    open.type = 'button';
    open.className = 'link';
    open.textContent = '查看原计划及审阅记录';
    open.addEventListener('click', () => loadPlan(campaign.legacy_plan).catch(error => notice(error.message, true)));
    const summary = document.createElement('p');
    summary.textContent = `基线 ${campaign.producer.old_snapshot} · 已采纳批次 ${campaign.legacy_selections?.length || 0}`;
    legacy.append(summary, open);
  }
  field('campaign-generate').hidden = !wave || !can('maintainer');
  field('campaign-submit-rehearsal').hidden = !wave || !can('verifier');
  field('campaign-export-bundle').hidden = !wave || !can('maintainer');
  refillOptions(field('campaign-change-repo'), (wave?.repositories || []).filter(item => estateRepo(item.repository_id)?.owner === workspace.actor)
    .map(item => [item.repository_id, repoLabel(item.repository_id)]), '选择当前波次仓库');
  field('campaign-waves').replaceChildren(...(campaign.waves || []).map((item, index) => {
    const prior = campaign.waves[index - 1];
    const state = index < campaign.active_wave ? '已完成' : index === campaign.active_wave ? '当前波次' : `等待 ${prior.wave_id}`;
    const conditions = campaignElement('div', undefined, 'campaign-wave-notes');
    conditions.append(campaignElement('strong', state), campaignElement('span', prior
      ? `${prior.wave_id} 的所有仓库均已登记采纳回执` : '冻结迁移计划'));
    const release = campaignElement('div', undefined, 'campaign-wave-notes');
    if (campaign.strategy === 'one-cut') {
      release.append(campaignElement('strong', '协调发布契约与消费仓'));
    } else if (index === 1) {
      release.append(campaignElement('strong', '迁移消费仓'));
      if (item.repositories.length > 1) release.append(campaignElement('span', '消费仓可并行准备补丁并独立审阅'));
    } else {
      release.append(campaignElement('strong', index === 0 ? '发布兼容契约' : '关闭兼容窗口'));
    }
    conditions.append(campaignElement('span', '登记采纳前须完成补丁审批和矩阵演练'));
    if (compatibility && item.wave_id === 'W3') {
      conditions.append(campaignElement('span', '复核所有消费仓已移除旧契约调用'));
      if (closeAfter) conditions.append(campaignElement('span', `关闭时间不得早于 ${dateLabel}`));
    }
    const progress = campaign.wave_progress || {};
    const repositories = campaignElement('div', undefined, 'campaign-wave-notes');
    const labels = {adopted: '已采纳', awaiting_adoption: '待采纳回执', baseline_drifted: '基线变化，需重新冻结', waiting_for_wave: '等待前置波次'};
    for (const {repository_id: id} of item.repositories) {
      const status = progress[item.wave_id]?.find(entry => entry.repository_id === id)?.state;
      const info = campaignElement('span', repoLabel(id) + (status ? ` · ${labels[status] || githubLabel(status)}` : ''));
      info.dataset.repository = id;
      repositories.append(info);
    }
    const blockers = (progress[prior?.wave_id] || []).filter(entry => entry.state !== 'adopted' && entry.state !== 'waiting_for_wave')
      .map(entry => repoLabel(entry.repository_id));
    if (blockers.length) conditions.append(campaignElement('span', '当前阻塞仓库 ' + blockers.join('、')));
    const step = makeCampaignCells(item.wave_id, release, repositories, conditions);
    step.dataset.wave = item.wave_id;
    step.tabIndex = -1;
    if (index === campaign.active_wave) step.setAttribute('aria-current', 'step');
    return step;
  }));
  const impact = campaign.impact;
  text('campaign-impact-summary', campaign.impact_restricted ? '仓库授权已变更，现有影响详情已隐藏。' :
    impact ? `影响分析覆盖 ${impact.consumer_count} 个消费仓，待确认调用 ${impact.unresolved} 个。` : '');
  field('campaign-impact').replaceChildren();
  for (const item of campaign.choices || []) {
    const note = document.createElement('p');
    note.textContent = `${item.strategy} · ${item.available ? '可选' : '受阻'} · ${item.reason}`;
    field('campaign-impact').append(note);
  }
  for (const change of impact?.changes || []) {
    const detail = document.createElement('details');
    const heading = document.createElement('summary');
    heading.textContent = `${change.previous.target} · ${change.consumer_edges.length} 处调用`;
    const info = campaignFacts(campaignElement('dl', undefined, 'facts'), [
      ['契约 ID', change.previous.symbol_id], ['提供方', repoLabel(campaign.producer.repository_id)],
      ['旧签名', change.previous.signature], ['新签名', change.current ? change.current.signature : '契约已移除'],
      ['移除字段', change.removed_fields?.join('、')],
    ]);
    const calls = campaignElement('ul', undefined, 'history');
    for (const edge of change.consumer_edges) {
      const location = edge.callsite.location;
      const item = campaignElement('li');
      item.append(campaignElement('strong', repoLabel(edge.repository)),
        campaignElement('small', `${location.path}${location.line ? ':' + location.line : ''} · ${edge.callsite.confidence === 'example' ? '契约示例' : '静态调用'}`));
      if (edge.callsite.reason) item.append(campaignElement('small', edge.callsite.reason));
      if (edge.callsite.example) item.append(campaignElement('pre', json(edge.callsite.example)));
      calls.append(item);
    }
    detail.append(heading, info, calls);
    if (change.previous.response_example) {
      const example = campaignElement('details');
      example.append(campaignElement('summary', '旧响应示例'), campaignElement('pre', json(change.previous.response_example)));
      detail.append(example);
    }
    field('campaign-impact').append(detail);
  }
  if (impact?.unresolved_calls?.length) {
    const detail = campaignElement('details');
    const calls = campaignElement('ul', undefined, 'history');
    for (const {repository, callsite} of impact.unresolved_calls) {
      const {path, line} = callsite.location;
      const item = campaignElement('li');
      item.append(campaignElement('strong', repoLabel(repository)),
        campaignElement('small', `${path}${line ? ':' + line : ''}`));
      if (callsite.target) item.append(campaignElement('code', callsite.target));
      if (callsite.reason) item.append(campaignElement('small', callsite.reason));
      calls.append(item);
    }
    detail.append(campaignElement('summary', '待人工确认的动态调用'), calls);
    field('campaign-impact').append(detail);
  }
}

const reviewPositionKey = repo => `${estateCampaign?.campaign_id}/${activeCampaignWave()?.wave_id}/${repo}`;
const hunkStatus = item => ({accept: '已批准', reject: '已退回'}[item.decision] || (item.suggested ? '待审阅' : '未列入建议'));

function showPatch(patch) {
  const frame = campaignElement('figure', undefined, 'patch-frame');
  const columns = campaignElement('figcaption', undefined, 'patch-columns');
  columns.append(campaignElement('span', '原始快照'), campaignElement('span', '建议补丁'));
  frame.append(columns);
  const source = campaignElement('div', undefined, 'patch-source');
  source.tabIndex = 0;
  source.setAttribute('aria-label', '带原始和建议行号的代码差异');
  frame.append(source);
  let before = 0, after = 0;
  const addLine = (number, marker, code, style) => {
    const line = campaignElement('div', undefined, 'patch-line ' + style);
    line.append(campaignElement('span', number, 'patch-number'), campaignElement('code', marker + code));
    return line;
  };
  const split = (kind, oldLine, newLine) => {
    const row = campaignElement('div', undefined, 'patch-row ' + kind);
    row.append(oldLine, newLine);
    source.append(row);
  };
  for (const line of patch.replace(/\n$/, '').split('\n')) {
    const range = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/.exec(line);
    if (range) {
      before = Number(range[1]);
      after = Number(range[2]);
      source.append(campaignElement('code', line, 'patch-region'));
    } else if ((!before && !after) || line.startsWith('\\')) {
      source.append(campaignElement('code', line, 'patch-region'));
    } else if (line[0] === '-') {
      split('removed', addLine(before++, '− ', line.slice(1), 'patch-removed'), campaignElement('div', undefined, 'patch-empty'));
    } else if (line[0] === '+') {
      split('added', campaignElement('div', undefined, 'patch-empty'), addLine(after++, '+ ', line.slice(1), 'patch-added'));
    } else {
      split('context', addLine(before++, '  ', line.slice(1), 'patch-context'), addLine(after++, '  ', line.slice(1), 'patch-context patch-context-copy'));
    }
  }
  return frame;
}

function renderHunk(candidate, item, focus) {
  const position = reviewPositionKey(candidate.repository_id);
  reviewPositions.set(position, {id: candidate.candidate_id, path: item.path});
  for (const entry of field('campaign-hunks').querySelectorAll('button')) {
    entry.setAttribute('aria-current', String(entry.dataset.path === item.path));
  }
  const panel = field('campaign-diff');
  const heading = campaignElement('h4', `${item.path}:${item.line}`);
  heading.tabIndex = -1;
  const copy = campaignButton('复制路径', () => navigator.clipboard.writeText(item.path));
  panel.replaceChildren(heading, campaignElement('p', `${repoLabel(candidate.repository_id)} · ${candidate.wave_id}`), copy,
    campaignFacts(campaignElement('dl', undefined, 'facts'), [
      ['原始快照', candidate.base_snapshot], ['目标快照', candidate.target_snapshot], ['补丁来源', '冻结快照差异'],
      ['建议选择', `${candidate.mode === 'model' ? '本地模型' : '确定性规则'}${item.suggested ? '选中' : '未选中'}`],
      ['补丁审批', hunkStatus(item)], ['评审人', item.reviewer], ['评审理由', item.reason],
    ]), showPatch(item.patch));
  const edges = estateCampaign?.impact?.changes?.flatMap(change => change.consumer_edges.map(edge => ({edge, target: change.previous.target}))) || [];
  const consumers = edges.filter(({edge}) => edge.repository === candidate.repository_id && edge.callsite.location.path === item.path);
  if (consumers.length) {
    const evidence = campaignElement('details');
    evidence.append(campaignElement('summary', '此文件的消费位置'));
    const references = campaignElement('ul');
    for (const {edge, target} of consumers) references.append(campaignElement('li', `${target} · ${edge.callsite.location.path}:${edge.callsite.location.line}`));
    evidence.append(references);
    panel.append(evidence);
  }
  if (focus) heading.focus();
  if (!can('reviewer') || workspace.actor === candidate.actor || candidate.state !== 'ready' || activeCampaignWave()?.wave_id !== candidate.wave_id) return;

  const form = campaignElement('form', undefined, 'inline');
  const decision = campaignElement('select');
  decision.setAttribute('aria-label', '审阅决定');
  if (item.suggested) decision.append(new Option('批准补丁', 'accept'));
  decision.append(new Option('退回', 'reject'), new Option('撤回决定', 'reset'));
  const reason = campaignElement('input');
  reason.required = true;
  reason.maxLength = 512;
  reason.placeholder = '审阅理由';
  reason.setAttribute('aria-label', '审阅理由');
  const submit = campaignElement('button', '记录');
  form.append(decision, reason, submit);
  form.addEventListener('submit', async evt => {
    evt.preventDefault();
    submit.disabled = true;
    const request = reviewRequest;
    try {
      const path = `${campaignPath()}/candidates/${candidate.candidate_id}/hunks/${item.hunk_id}`;
      const result = await api(path, {candidate_rev: candidate.revision, decision: decision.value, reason: reason.value.trim()});
      if (request !== reviewRequest || estateCandidate?.candidate_id !== candidate.candidate_id) return;
      renderEstateCandidate(result, true);
      notice('已保存审阅决定。');
    } catch (error) { notice(error.message, true); }
    finally { submit.disabled = false; }
  });
  panel.append(form);
}

function renderCampaignUsage(candidate) {
  const list = field('campaign-model-usage');
  list.hidden = !candidate;
  const usage = candidate?.usage;
  if (!usage) {
    campaignFacts(list, candidate ? [['模型用量', candidate.mode === 'rule' ? '确定性差异未调用模型' : '暂无计数记录']] : []);
    return;
  }
  const mode = {live: '实时推理', recorded: '离线录制'}[usage.mode] || usage.mode;
  const counts = usage.metered
    ? [['计数口径', '模型服务返回的 token'], ['输入', `${usage.prompt_tokens} token`], ['输出', `${usage.completion_tokens} token`]]
    : [['计数口径', '模型服务未返回 token，用量未知']];
  campaignFacts(list, [
    ['运行方式', mode], ['模型', usage.model], ['服务', usage.provider],
    ['用量记录', campaignLabel(usage.state)], ...counts,
    ['耗时', usage.request_sha256 ? `${usage.duration_ms} ms` : undefined],
  ]);
}

function renderLinkedRehearsal() {
  const panel = field('campaign-linked-rehearsal');
  panel.replaceChildren();
  if (!estateCandidate || estateRehearsal?.wave_id !== estateCandidate.wave_id) return;
  const pairs = estateRehearsal.pairs?.filter(pair => [pair.provider, pair.consumer].some(pin =>
    pin.repository_id === estateCandidate.repository_id && pin.snapshot_id === estateCandidate.target_snapshot) && pair.evidence?.length) || [];
  if (!pairs.length) return;
  const first = pairs.find(pair => pair.state !== 'passed') || pairs[0];
  panel.append(campaignButton(`查看目标快照的演练证据 · ${estateRehearsal.wave_id} · ${pairs.length} 个组合`, () => {
    const detail = Array.from(field('campaign-pairs').rows).find(row => row.dataset.pair === first.pair_id)?.querySelector('td > details');
    if (!detail) return;
    detail.open = true;
    const attempt = Array.from(detail.querySelectorAll(':scope > details')).at(-1);
    if (attempt) attempt.open = true;
    detail.querySelector('summary').focus();
  }));
}

function renderEstateCandidate(candidate, focus = false, preferredRepo = candidate?.repository_id) {
  estateCandidate = candidate;
  const selection = field('campaign-review-repo');
  const repositories = new Set((activeCampaignWave()?.repositories || []).map(repo => repo.repository_id));
  if (candidate) repositories.add(candidate.repository_id);
  if (preferredRepo === undefined && repositories.has(selection.value)) preferredRepo = selection.value;
  const chosen = preferredRepo || repositories.values().next().value || '';
  refillOptions(selection, [...repositories].map(repo => [repo, repoLabel(repo)]), '选择仓库', chosen);
  field('campaign-review').hidden = !repositories.size;
  field('campaign-candidate-id').value = candidate?.candidate_id || '';
  text('campaign-model-status', candidate ? `${campaignLabel(candidate.state)} · ${candidate.hunks?.length || 0} 个补丁 · ${candidate.candidate_hash || candidate.candidate_id}` +
    (candidate.failure ? ` · ${candidate.failure}` : '') : '');
  renderCampaignUsage(candidate);
  renderLinkedRehearsal();
  const list = field('campaign-hunks');
  const panel = field('campaign-diff');
  list.replaceChildren();
  panel.replaceChildren();
  if (!candidate?.hunks?.length) {
    panel.append(campaignElement('p', candidate ? '该候选暂无可见补丁。' : '请读回此仓库的候选编号。'));
    return;
  }
  for (const item of candidate.hunks) {
    const button = campaignButton(`${item.path} · ${hunkStatus(item)}`, () => renderHunk(candidate, item, true), 'file');
    button.dataset.path = item.path;
    list.append(button);
  }
  const position = reviewPositionKey(candidate.repository_id);
  renderHunk(candidate, candidate.hunks.find(item => item.path === reviewPositions.get(position)?.path) || candidate.hunks[0], focus);
}

function renderEstateRehearsal(result) {
  estateRehearsal = result;
  field('campaign-rehearsal-id').value = result?.rehearsal_id || '';
  text('campaign-matrix-state', result ? `${campaignLabel(result.state)} · 波次 ${result.wave_id} · ${result.pairs?.length || 0} 个组合 · 演练 ${result.rehearsal_id} · 矩阵 ${result.matrix_id}` : '');
  field('campaign-retry-rehearsal').hidden = result?.state !== 'blocked' || !can('verifier');
  field('campaign-pairs').replaceChildren(...(result?.pairs || []).map(pair => {
    const details = campaignElement('details');
    details.append(campaignElement('summary', `查看证据 · ${pair.evidence?.length || 0} 次执行`),
      campaignFacts(campaignElement('dl', undefined, 'facts'), [
        ['演练编号', result.rehearsal_id], ['组合编号', pair.pair_id],
        ['提供方', repoLabel(pair.provider.repository_id)], ['提供方输入', pair.provider.snapshot_id],
        ['消费方输入', pair.consumer.snapshot_id], ['测试文件', `${pair.provider_test} · ${pair.consumer_test}`],
      ]));
    for (const [index, attempt] of (pair.evidence || []).entries()) {
      const execution = campaignElement('details');
      execution.open = index === pair.evidence.length - 1 && attempt.state !== 'passed';
      execution.append(campaignElement('summary', `第 ${index + 1} 次 · ${campaignLabel(attempt.state)}`),
        campaignFacts(campaignElement('dl', undefined, 'facts'), [
          ['命令', attempt.command], ['运行环境', attempt.image], ['退出码', String(attempt.exit_code)],
          ['耗时', `${attempt.milliseconds} ms`], ['输出字节', `${attempt.output_bytes} B`], ['证据摘要', attempt.evidence_sha256],
        ]));
      if (attempt.response_excerpt) {
        const log = campaignElement('pre', undefined, 'campaign-excerpt');
        const lines = attempt.response_excerpt.split('\n').map((line, index) => {
          const source = campaignElement('span', line);
          source.dataset.line = index + 1;
          if (index > 0) log.append('\n');
          log.append(source);
          return source;
        });
        const firstOutput = lines.find(line => line.textContent.trim()) || lines[0];
        firstOutput.tabIndex = -1;
        if (attempt.state !== 'passed') {
          execution.append(campaignButton('定位失败输出', () => firstOutput.focus(), 'secondary'));
        }
        execution.append(log);
      }
      details.append(execution);
    }
    const wave = Array.from(field('campaign-waves').rows).find(row => row.dataset.wave === result.wave_id);
    if (wave) {
      details.append(campaignButton(`返回波次 ${result.wave_id}`, () => {
        details.open = false;
        wave.focus();
      }, 'secondary'));
    }
    const row = makeCampaignCells(pair.combination, repoLabel(pair.consumer.repository_id), campaignLabel(pair.state), details);
    row.dataset.pair = pair.pair_id;
    row.classList.toggle('failed-pair', result.failed_pairs?.includes(pair.pair_id) || pair.state === 'failed');
    return row;
  }));
  renderLinkedRehearsal();
}

async function updateEstateRehearsal(request) {
  const revision = ++rehearsalRequest;
  try {
    const result = await request;
    if (rehearsalRequest === revision) renderEstateRehearsal(result);
  } catch (error) {
    if (rehearsalRequest === revision) throw error;
  }
}

function renderEstateBundle(bundle) {
  estateBundle = bundle;
  field('campaign-bundle-id').value = bundle?.bundle_id || '';
  const commit = bundle?.adoption_ref ? campaignButton(bundle.adoption_ref,
    () => navigator.clipboard.writeText(bundle.adoption_ref), 'link') : '待登记采纳';
  if (commit instanceof Node) commit.setAttribute('aria-label', '复制实际采纳提交 ' + bundle.adoption_ref);
  campaignFacts(field('campaign-bundle-state'), bundle ? [
    ['仓库与波次', `${repoLabel(bundle.repository_id)} · ${bundle.wave_id}`],
    ['导出状态', bundle.bundle_hash ? '已导出' : campaignLabel(bundle.state)], ['导出摘要', bundle.bundle_hash],
    ['采纳状态', bundle.state === 'adopted' ? '已采纳' : '待采纳'],
    ['实际采纳提交', commit], ['采纳快照', bundle.observed_snapshot], ['原始快照', bundle.base_snapshot],
    ['当前基线', bundle.current_snapshot], ['演练编号', bundle.rehearsal_id],
  ] : []);
  field('campaign-download').hidden = !bundle?.patch;
  field('campaign-adopt').hidden = bundle?.state !== 'ready' || bundle.owner !== workspace.actor;
  loadGithubDelivery(bundle).catch(error => notice(error.message, true));
  field('campaign-rebase').hidden = bundle?.state !== 'drifted' || bundle.owner !== workspace.actor || !bundle.current_snapshot;
}

async function receiveBundle(request) {
  try {
    return await request;
  } catch (error) {
    if (error.receipt?.state === 'drifted') renderEstateBundle(error.receipt);
    throw error;
  }
}

function campaignRepoDigests(campaign, wave) {
  const values = new Set();
  const append = (provider, revision) => {
    values.add(provider);
    for (const consumer of campaign.consumers) values.add(consumer[revision]);
  };
  if (campaign.strategy === 'one-cut' || wave === 'W1') append(campaign.producer.old_snapshot, 'old_snapshot');
  if (campaign.strategy !== 'one-cut' && wave !== 'W3') append(campaign.compatible_snapshot, 'old_snapshot');
  if (campaign.strategy !== 'one-cut' && wave !== 'W1') append(campaign.compatible_snapshot, 'next_snapshot');
  if (campaign.strategy === 'one-cut' || wave !== 'W1') append(campaign.producer.next_snapshot, 'next_snapshot');
  return [...values].sort();
}

handle('campaign-open', 'click', async () => {
  const view = field('campaign-workbench');
  view.hidden = !view.hidden;
  field('campaign-open').setAttribute('aria-expanded', String(!view.hidden));
  if (!view.hidden) await refreshCampaignWorkspace();
});
handle('campaign-refresh', 'click', () => refreshCampaignWorkspace());
field('estate-repo').addEventListener('change', selectRepository);
handle('estate-catalog', 'click', async () => {
  const repo = estateRepo(value('estate-repo'));
  const data = await api(`${estateEndpoint}/${repo.repository_id}/contracts`);
  text('estate-catalog-output', json(data));
  field('estate-catalog-panel').hidden = false;
  field('estate-catalog-panel').open = true;
});
handle('estate-register', 'submit', async () => {
  const repo = await api(estateEndpoint, {package: value('estate-package'), origin: value('estate-origin'), version: value('estate-version'), owner: value('estate-owner')});
  field('estate-register').reset();
  await refreshCampaignWorkspace(repo.repository_id);
});
handle('estate-policy', 'submit', async () => {
  const repo = estateRepo(value('estate-repo'));
  await api(`${estateEndpoint}/${repo.repository_id}/policy`, {expected_revision: repo.revision, allowed_paths: parts('estate-index'),
    model_paths: parts('estate-model'), export_paths: parts('estate-export'), runner_profiles: parts('estate-runners')}, undefined, 'PUT');
  await refreshCampaignWorkspace(repo.repository_id);
});
handle('estate-import', 'submit', async () => {
  const repo = estateRepo(value('estate-repo'));
  const file = field('estate-pin-file').files[0];
  if (!file || file.size > 32 * 1024 * 1024) throw new Error('请选择 32 MB 以内的快照 JSON。');
  const capture = JSON.parse(await file.text());
  const data = capture.snapshot || capture;
  if (!idPattern.test(data?.sha256 || '')) throw new Error('快照文件缺少 SHA-256。');
  await api(`${estateEndpoint}/${repo.repository_id}/snapshots`, {expected_revision: repo.revision, version: value('estate-pin-version'),
    snapshot: data, stage_only: field('estate-stage').checked});
  field('estate-pin-file').value = '';
  notice(`已导入快照 ${data.sha256}`);
  await refreshCampaignWorkspace(repo.repository_id);
});
field('campaign-list').addEventListener('change', async () => {
  const id = value('campaign-list');
  if (!id) { field('campaign-detail').hidden = true; return; }
  try {
    const campaign = await api(campaignEndpoint + '/' + id);
    if (value('campaign-list') === id) renderCampaign(campaign);
  }
  catch (error) { notice(error.message, true); }
});
field('campaign-add-consumer').addEventListener('click', addCampaignConsumer);
field('campaign-provider').addEventListener('change', () => {
  field('campaign-provider-old').value = estateRepo(value('campaign-provider'))?.snapshot_id || '';
});
field('campaign-strategy').addEventListener('change', () => {
  const direct = value('campaign-strategy') === 'one-cut';
  field('campaign-bridge-label').hidden = direct;
  field('campaign-provider-bridge').required = !direct;
});
handle('campaign-create', 'submit', async () => {
  const consumers = [...field('campaign-consumers').children].map(section => {
    const get = name => section.querySelector(`[name=${name}]`).value.trim();
    return {repository_id: get('repository'), old_snapshot: get('old'), next_snapshot: get('next'), test_path: get('test'), language: get('language')};
  });
  const strategy = value('campaign-strategy');
  const campaign = await api(campaignEndpoint, {name: value('campaign-name'), strategy, producer: {repository_id: value('campaign-provider'),
    old_snapshot: value('campaign-provider-old'), next_snapshot: value('campaign-provider-next'), test_path: value('campaign-provider-test'), language: 'php'},
    compatible_snapshot: strategy === 'one-cut' ? '' : value('campaign-provider-bridge'), provider_router: value('campaign-router'), consumers,
    legacy_targets: value('campaign-legacy').split('\n').map(line => line.trim()).filter(Boolean), contract_set: value('campaign-contract-set'), runner_profile: value('campaign-runner')});
  await refreshCampaignWorkspace(undefined, campaign.campaign_id);
});
handle('campaign-legacy-import', 'submit', async () => {
  const campaign = await api(campaignEndpoint + '/legacy', {name: value('campaign-legacy-name'), plan_id: value('campaign-legacy-plan')});
  await refreshCampaignWorkspace(undefined, campaign.campaign_id);
});
async function updateCampaignPlan(action, input) {
  const path = campaignPath();
  await api(path + '/' + action, input);
  const campaign = await api(path);
  if (value('campaign-list') === campaign.campaign_id) renderCampaign(campaign);
}

handle('campaign-schedule', 'submit', () => updateCampaignPlan('schedule', {campaign_rev: estateCampaign.campaign_rev,
  close_compatibility_after: new Date(value('campaign-close-after')).toISOString()}));
handle('campaign-freeze', 'click', () => updateCampaignPlan('freeze', {campaign_rev: estateCampaign.campaign_rev}));
handle('campaign-review-repo', 'change', async () => {
  const repo = value('campaign-review-repo');
  const position = reviewPositions.get(reviewPositionKey(repo));
  const request = ++reviewRequest;
  renderEstateCandidate(undefined, false, repo);
  if (!position) return;
  const candidate = await api(`${campaignPath()}/candidates/${position.id}`);
  if (request === reviewRequest) renderEstateCandidate(candidate);
});
handle('campaign-generate', 'submit', async () => {
  const mode = value('campaign-mode');
  const request = ++reviewRequest;
  const candidate = await api(campaignPath() + '/candidates', {campaign_rev: estateCampaign.campaign_rev, wave_id: activeCampaignWave().wave_id,
    repository_id: value('campaign-change-repo'), mode, token_budget: mode === 'model' ? 9000 : 0});
  if (request === reviewRequest) renderEstateCandidate(candidate, true);
});
handle('campaign-find-candidate', 'submit', async () => {
  const request = ++reviewRequest;
  const candidate = await api(campaignPath() + '/candidates/' + encodeURIComponent(value('campaign-candidate-id')));
  if (request === reviewRequest) renderEstateCandidate(candidate, true);
});
handle('campaign-submit-rehearsal', 'click', async () => {
  const wave = activeCampaignWave().wave_id;
  await updateEstateRehearsal(api(campaignPath() + '/rehearsals', {campaign_rev: estateCampaign.campaign_rev, wave_id: wave,
    repo_digests: campaignRepoDigests(estateCampaign, wave), contract_set: estateCampaign.contract_set, runner_profile: estateCampaign.runner_profile}));
});
handle('campaign-find-rehearsal', 'submit', () => updateEstateRehearsal(api(campaignPath() + '/rehearsals/' + encodeURIComponent(value('campaign-rehearsal-id')))));
handle('campaign-retry-rehearsal', 'click', () => updateEstateRehearsal(api(`${campaignPath()}/rehearsals/${estateRehearsal.rehearsal_id}/retry`, {})));
handle('campaign-find-bundle', 'submit', async () => renderEstateBundle(await api(campaignPath() + '/bundles/' + encodeURIComponent(value('campaign-bundle-id')))));
handle('campaign-export-bundle', 'click', async () => {
  if (!estateCandidate || !estateRehearsal) throw new Error('请先读回已审阅的候选和通过的演练。');
  renderEstateBundle(await receiveBundle(api(campaignPath() + '/bundles', {campaign_rev: estateCampaign.campaign_rev,
    candidate_id: estateCandidate.candidate_id, rehearsal_id: estateRehearsal.rehearsal_id})));
});
handle('campaign-rebase', 'submit', async () => {
  await updateCampaignPlan('rebase', {campaign_rev: estateCampaign.campaign_rev,
    repository_id: estateBundle.repository_id, current_snapshot: estateBundle.current_snapshot, target_snapshot: value('campaign-rebase-target')});
  renderEstateCandidate(undefined);
  renderEstateRehearsal(undefined);
  renderEstateBundle(undefined);
  notice('已更新基线，请重新审阅补丁并运行演练。');
});
handle('campaign-download', 'click', () => {
  download(`migration-${estateBundle.bundle_id.slice(0, 8)}.patch`, estateBundle.patch, 'text/x-diff');
  download('migration-bundle.json', json(estateBundle), 'application/json');
});
handle('campaign-adopt', 'submit', async () => {
  const bundle = await receiveBundle(api(`${campaignPath()}/bundles/${estateBundle.bundle_id}/adopt`, {campaign_rev: estateCampaign.campaign_rev,
    adoption_ref: value('campaign-adoption-ref'), observed_snapshot: value('campaign-observed')}));
  await refreshCampaignWorkspace();
  renderEstateBundle(bundle);
});
