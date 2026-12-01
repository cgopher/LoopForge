// Exercises the ZIP/GitHub skill-package import entry without a browser: the
// page script is loaded in a VM with a minimal DOM stub, so these assertions
// cover gating, validation, request building and async race handling.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

const source = fs.readFileSync(process.argv[2], 'utf8');
const calls = [];
const elements = new Map();

function makeElement() {
  return {
    textContent: '', innerHTML: '', hidden: false, disabled: false, value: '',
    open: false, dataset: {}, open_: false,
    classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
    setAttribute() {}, getAttribute() { return null; },
    querySelector() { return null; }, querySelectorAll() { return []; },
    addEventListener() {}, focus() {},
    showModal() { this.open = true; }, close() { this.open = false; },
  };
}
const element = (selector) => {
  if (!elements.has(selector)) elements.set(selector, makeElement());
  return elements.get(selector);
};

const ctx = {
  console, URL, AbortController, FormData, Blob, File, Promise, setTimeout,
  state: {}, calls,
  $: element,
  $$: () => [],
  escapeHTML: (value) => String(value ?? ''),
  huiIcon: () => '',
  fmtBytes: (value) => `${value}B`,
  isPlatformAdmin: () => !!ctx.state.platformAdmin,
  // Defined in app.js, which loads after this page script.
  currentProject: () => (ctx.state.data?.projects || []).find((p) => p.id === ctx.state.projectFilter),
  toast: (message) => calls.push(['toast', message]),
  openAssetDetail: async (id) => calls.push(['detail', id]),
  api: async (url, options) => {
    calls.push(['api', url, options]);
    return ctx.onApi ? ctx.onApi(url, options) : {};
  },
};
vm.createContext(ctx);
vm.runInContext(source, ctx);

function reset() {
  ctx.state = {
    projectFilter: 'p1',
    assetType: 'skills',
    skillScope: 'project',
    selectedAsset: null,
    currentView: 'skills',
    authRequired: false,
    currentUser: null,
    platformAdmin: false,
    data: {
      projects: [{ id: 'p1', name: '本项目' }, { id: 'p2', name: '平台公共', restricted: true }],
      skills: [{ id: 'taken', name: 'Taken' }],
    },
    skillImportModal: null,
  };
  calls.length = 0;
  elements.clear();
  ctx.onApi = null;
}
function modal(overrides = {}) {
  return {
    projectId: 'p1', projectName: '本项目',
    identity: `${!!ctx.state.authRequired}:${ctx.state.currentUser?.id || ''}`,
    opener: null, kind: 'zip', file: null, url: '', ref: '', path: '',
    preview: null, candidateIndex: -1, id: '', name: '', description: '',
    busy: '', error: '', request: 0, controller: null, sourceTouched: false,
    ...overrides,
  };
}
const pinnedSource = {
  kind: 'github', url: 'https://github.com/acme/skills', commit: 'c'.repeat(40),
};
const candidate = {
  path: 'skills/pdf', name: 'PDF Helper', description: '读取 PDF',
  suggestedId: 'pdf-helper', fileCount: 2, totalBytes: 8,
  files: [{ path: 'SKILL.md', size: 3 }, { path: 'scripts/run.sh', size: 5 }],
};

async function main() {
// ---------- The entry only exists where a ZIP/GitHub import can persist ----------
reset();
assert.equal(ctx.skillImportListContext(), true, 'a writable project skill list offers the import');
ctx.state.assetType = 'mcp';
assert.equal(ctx.skillImportListContext(), false, 'only the skills tab offers the import');
reset();
ctx.state.selectedAsset = 'taken';
assert.equal(ctx.skillImportListContext(), false, 'an open skill detail hides the import');
reset();
ctx.state.projectFilter = '';
assert.equal(ctx.skillImportListContext(), false, 'a project is required');
reset();
ctx.state.projectFilter = 'p2';
assert.equal(ctx.skillImportListContext(), false, 'restricted projects do not offer the import');
reset();
ctx.state.authRequired = true;
ctx.state.currentUser = { id: 7 };
ctx.state.data.projects[0] = { id: 'p1', name: '本项目', ownerId: 9, members: [{ userId: 7, role: 'viewer' }] };
assert.equal(ctx.skillImportListContext(), false, 'viewers may preview but cannot import');
ctx.state.data.projects[0].members = [{ userId: 7, role: 'member' }];
assert.equal(ctx.skillImportListContext(), true, 'members may import');
ctx.state.platformAdmin = true;
ctx.state.data.projects[0].members = [];
assert.equal(ctx.skillImportListContext(), true, 'platform admins may import');

// ---------- Source validation happens before any request ----------
reset();
assert.match(ctx.skillImportSourceProblem({ kind: 'zip', file: null }), /请选择 ZIP/);
assert.match(ctx.skillImportSourceProblem({ kind: 'zip', file: { name: 'a.tar', size: 9 } }), /仅支持 ZIP/);
assert.match(ctx.skillImportSourceProblem({ kind: 'zip', file: { name: 'a.zip', size: 0 } }), /为空/);
assert.match(ctx.skillImportSourceProblem({ kind: 'zip', file: { name: 'a.zip', size: 64 * 1024 * 1024 + 1 } }), /64 MiB/);
assert.equal(ctx.skillImportSourceProblem({ kind: 'zip', file: { name: 'a.zip', size: 64 * 1024 * 1024 } }), '');
assert.match(ctx.skillImportSourceProblem({ kind: 'github', url: '' }), /GitHub/);
assert.match(ctx.skillImportSourceProblem({ kind: 'github', url: 'http://github.com/acme/skills' }), /https:\/\/github.com/);
assert.match(ctx.skillImportSourceProblem({ kind: 'github', url: 'https://acme:token@github.com/acme/skills' }), /https:\/\/github.com/);
assert.match(ctx.skillImportSourceProblem({ kind: 'github', url: 'https://github.com:8443/acme/skills' }), /https:\/\/github.com/);
assert.match(ctx.skillImportSourceProblem({ kind: 'github', url: 'https://gitlab.com/acme/skills' }), /https:\/\/github.com/);
assert.match(ctx.skillImportSourceProblem({ kind: 'github', url: 'https://github.com/acme' }), /owner\/repo/);
assert.equal(ctx.skillImportSourceProblem({ kind: 'github', url: 'https://github.com/acme/skills' }), '');
assert.equal(ctx.skillImportSourceProblem({ kind: 'github', url: 'https://github.com/acme/skills/tree/main/skills/pdf' }), '');

// ---------- Metadata is validated against the catalog before import ----------
reset();
const meta = modal({ preview: { source: { kind: 'zip', filename: 'a.zip' }, candidates: [candidate] }, candidateIndex: 0, id: 'pdf-helper', name: 'PDF Helper' });
assert.equal(ctx.skillImportMetadataProblem(meta), '');
meta.id = 'taken';
assert.match(ctx.skillImportMetadataProblem(meta), /已存在/);
meta.id = 'pdf helper';
assert.match(ctx.skillImportMetadataProblem(meta), /标识/);
meta.id = 'pdf-helper';
meta.name = '   ';
assert.match(ctx.skillImportMetadataProblem(meta), /名称/);
meta.name = '名'.repeat(101);
assert.match(ctx.skillImportMetadataProblem(meta), /100/);
meta.name = 'PDF';
meta.description = 'x'.repeat(4001);
assert.match(ctx.skillImportMetadataProblem(meta), /4000/);
meta.description = '';
meta.candidateIndex = -1;
assert.match(ctx.skillImportMetadataProblem(meta), /先预览/);

// ---------- A preview must be complete and, for GitHub, pinned ----------
const previewPayload = { source: pinnedSource, candidates: [candidate] };
const normalized = ctx.skillImportCheckedPreview(previewPayload, { kind: 'github' });
assert.equal(normalized.candidates[0].fileCount, 2);
assert.equal(normalized.candidates[0].totalBytes, 8);
assert.throws(() => ctx.skillImportCheckedPreview({ source: { kind: 'zip' }, candidates: [candidate] }, { kind: 'github' }), /未找到/);
assert.throws(() => ctx.skillImportCheckedPreview({ source: pinnedSource, candidates: [] }, { kind: 'github' }), /未找到/);
assert.throws(() => ctx.skillImportCheckedPreview({ source: { kind: 'github', url: pinnedSource.url, commit: 'main' }, candidates: [candidate] }, { kind: 'github' }), /commit/);
assert.throws(() => ctx.skillImportCheckedPreview({ source: pinnedSource, candidates: [{ path: 'x', files: [] }] }, { kind: 'github' }), /不完整/);
assert.throws(() => ctx.skillImportCheckedPreview({ source: { kind: 'github', url: pinnedSource.url, commit: 'c'.repeat(40) }, candidates: [{ path: '.', files: [{ path: 7 }] }] }, { kind: 'github' }), /不完整/);
// A ZIP preview needs no commit at all.
assert.equal(ctx.skillImportCheckedPreview({ source: { kind: 'zip', filename: 'a.zip' }, candidates: [candidate] }, { kind: 'zip' }).candidates.length, 1);

// ---------- Confirmation pins the previewed commit, not a moving branch ----------
reset();
const github = modal({
  kind: 'github', url: 'https://github.com/acme/skills/tree/main/skills/pdf', ref: 'main', path: 'skills/pdf',
  preview: { source: pinnedSource, candidates: [candidate] }, candidateIndex: 0,
  id: 'pdf-helper', name: 'PDF Helper', description: '读取 PDF',
});
const previewBody = ctx.skillImportBody(github, false);
assert.equal(previewBody.url, 'https://github.com/acme/skills/tree/main/skills/pdf');
assert.equal(previewBody.ref, 'main');
assert.equal(previewBody.path, 'skills/pdf');
assert.equal(previewBody.id, undefined, 'a preview must not carry install metadata');
const confirmBody = ctx.skillImportBody(github, true);
assert.equal(confirmBody.url, pinnedSource.url, 'import uses the canonical repository URL');
assert.equal(confirmBody.ref, pinnedSource.commit, 'import pins the previewed commit');
assert.equal(confirmBody.path, 'skills/pdf', 'import uses the previewed directory');
assert.equal(confirmBody.id, 'pdf-helper');
assert.equal(confirmBody.name, 'PDF Helper');
assert.equal(confirmBody.description, '读取 PDF');

reset();
const zip = modal({
  kind: 'zip', path: 'typed/elsewhere', file: new File(['zip'], 'pdf.zip', { type: 'application/zip' }),
  preview: { source: { kind: 'zip', filename: 'PDF.zip' }, candidates: [{ ...candidate, path: '.' }] },
  candidateIndex: 0, id: 'pdf-helper', name: 'PDF Helper',
});
const zipConfirm = ctx.skillImportBody(zip, true);
assert.equal(zipConfirm.get('projectId'), 'p1');
assert.equal(zipConfirm.get('path'), '.', 'the imported directory comes from the preview');
assert.equal(zipConfirm.get('id'), 'pdf-helper');
assert.ok(zipConfirm.get('file') instanceof Blob, 'the chosen ZIP file is resubmitted');

// ---------- A failed import keeps the dialog open so it can be retried ----------
reset();
const failing = modal({
  kind: 'github', url: pinnedSource.url, preview: { source: pinnedSource, candidates: [candidate] },
  candidateIndex: 0, id: 'pdf-helper', name: 'PDF Helper',
});
ctx.state.skillImportModal = failing;
ctx.onApi = async () => { throw new Error('技能标识「pdf-helper」已存在，请换一个标识；导入不会覆盖已有技能'); };
await ctx.confirmSkillImport();
assert.equal(ctx.state.skillImportModal, failing, 'a rejection must not close the dialog');
assert.match(failing.error, /不会覆盖/);
assert.equal(failing.busy, '');
assert.ok(!calls.some(([kind, id]) => kind === 'detail' && id === 'pdf-helper'), 'nothing is opened on failure');

// ---------- A successful import refreshes the list and opens the new skill ----------
reset();
const working = modal({
  kind: 'github', url: pinnedSource.url, preview: { source: pinnedSource, candidates: [candidate] },
  candidateIndex: 0, id: 'pdf-helper', name: 'PDF Helper',
});
ctx.state.skillImportModal = working;
ctx.onApi = async () => ({ skill: { id: 'pdf-helper', projectId: 'p1', name: 'PDF Helper' } });
await ctx.confirmSkillImport();
assert.equal(ctx.state.skillImportModal, null, 'a successful import closes the dialog');
assert.ok(ctx.state.data.skills.some((skill) => skill.id === 'pdf-helper'), 'the new skill joins the list');
assert.ok(calls.some(([kind, id]) => kind === 'detail' && id === 'pdf-helper'), 'the new skill is opened');
assert.ok(calls.some(([kind]) => kind === 'toast'));

// ---------- A late preview response never mutates a closed dialog ----------
reset();
const stale = modal({ kind: 'zip', file: new File(['zip'], 'pdf.zip'), sourceTouched: true });
ctx.state.skillImportModal = stale;
let resolvePreview;
ctx.onApi = () => new Promise((resolve) => { resolvePreview = resolve; });
const pending = ctx.previewSkillImport();
await Promise.resolve();
ctx.closeSkillImport({ force: true, restoreFocus: false });
resolvePreview(previewPayload);
await pending;
assert.equal(ctx.state.skillImportModal, null, 'the closed dialog stays closed');
assert.equal(stale.preview, null, 'a superseded preview must be dropped');
assert.equal(stale.error, '', 'a stale response must not report an error on the old dialog');

}

main().then(
  () => console.log('skill_import_test.js: ok'),
  (err) => { console.error(err); process.exit(1); },
);
