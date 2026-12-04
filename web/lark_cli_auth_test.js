'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

const queue=[];
const dialogBody={innerHTML:'',closest:()=>({classList:{contains:()=>true}})};
const simple=()=>({hidden:false,textContent:'',focus(){}});
// Mirror the real shared dialog template: it has #confirmPromptWrap, never
// #confirmPrompt. Missing ids must resolve to null, not to a stub.
const promptWrap=simple();
const okBtn=simple();
const cancelBtn=simple();
const nodes={'#confirmMessage':dialogBody,'#confirmTitle':simple(),'#confirmPromptWrap':promptWrap,'#confirmOkBtn':okBtn,'#confirmCancelBtn':cancelBtn,'#confirmModal':{classList:{contains:()=>true}}};
let resolveDialog,closed=0,postConnect=0,polls=0;const connectBodies=[];
const flowStart={flowId:'flow-test',phase:'awaiting_app_registration',verificationUri:'https://open.feishu.cn/page/cli?user_code=APP-CODE',userCode:'APP-CODE',qrDataUrl:'data:image/png;base64,AA=='};
const flowUser={flowId:'flow-test',phase:'awaiting_user_authorization',verificationUri:'https://passport.feishu.cn/oauth?code=USER-CODE',userCode:'USER-CODE',qrDataUrl:'data:image/png;base64,BB=='};
const host={
  isConnected:true,innerHTML:'',dataset:{},
  querySelector:()=>null,
  addEventListener(type,handler){this.click=handler},
  appendChild(){},
};
const ctx={
  URL,
  state:{currentUser:{id:42}},
  document:{querySelector:selector=>nodes[selector]||null},
  escapeHTML:value=>String(value).replace(/[&<>"']/g,ch=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[ch])),
  $:selector=>nodes[selector]||null,
  setTimeout:fn=>{queue.push(fn);return queue.length},
  clearTimeout:()=>{},
  toast:()=>{},
  afOpenDialog:setup=>{setup({});return new Promise(resolve=>{resolveDialog=resolve})},
  confirmPromiseResolve:value=>{closed++;resolveDialog?.(value)},
  api:async(path,options={})=>{
    if(options.method==='POST'&&path.endsWith('/flows')){postConnect++;connectBodies.push(options.body||'');return flowStart}
    if(options.method==='POST')throw new Error('unexpected write');
    if(!path.includes('flowId='))return flowStart;
    polls++;
    return polls===1?flowUser:{flowId:'flow-test',phase:'connected',available:true,identity:'user',userName:'测试用户',device_code:'must-not-render'};
  },
};
vm.createContext(ctx);
vm.runInContext(fs.readFileSync(process.argv[2],'utf8')+'\n;globalThis.__cloud={cloudLarkDialogHTML,cloudLarkPanelHTML,mountCloudLarkPanel};',ctx);
const ui=ctx.__cloud;

const app=ui.cloudLarkDialogHTML(flowStart);
assert.match(app,/第 1 步（共 2 步）/);
assert.match(app,/target="_blank" rel="noopener noreferrer"/);
assert.match(app,/data:image\/png;base64,AA==/);
const user=ui.cloudLarkDialogHTML(flowUser);
assert.match(user,/第 2 步（共 2 步）/);
assert.match(user,/USER-CODE/);
assert.doesNotMatch(user,/APP-CODE/);
assert.doesNotMatch(ui.cloudLarkDialogHTML({phase:'awaiting_user_authorization',verificationUri:'javascript:alert(1)'}),/javascript:/);
assert.doesNotMatch(ui.cloudLarkDialogHTML({phase:'awaiting_user_authorization',qrDataUrl:'data:image/svg+xml,bad'}),/<img/);
assert.match(ui.cloudLarkPanelHTML({phase:'connected',available:true,identity:'user',userName:'测试用户'}),/新对话会自动复用/);
assert.match(ui.cloudLarkPanelHTML({}),/无需内置浏览器/);
// A tenant that already owns the app must be able to authorize it directly.
const existing=ui.cloudLarkPanelHTML({});
assert.match(existing,/data-cloud-lark-appid/);
assert.match(existing,/data-cloud-lark-secret/);
assert.match(existing,/data-cloud-lark-connect-existing/);
assert.match(existing,/不会新建应用/);
assert.doesNotMatch(ui.cloudLarkPanelHTML({phase:'connected',available:true,identity:'user'}),/data-cloud-lark-appid/);
// A broken stored application must be resettable from the panel.
assert.match(ui.cloudLarkPanelHTML({phase:'failed',error:'x'}),/data-cloud-lark-reset/);
assert.doesNotMatch(ui.cloudLarkPanelHTML({}),/data-cloud-lark-reset/);

(async()=>{
  await ui.mountCloudLarkPanel(host);
  assert.match(host.innerHTML,/查看授权/);
  const opening=host.click({target:{closest:()=>({matches:selector=>selector==='[data-cloud-lark-connect]'})}});
  assert.equal(postConnect,1);
  for(let i=0;i<5&&!queue.length;i++)await Promise.resolve();
  assert.ok(queue.length,'authorization starts polling after the first event');
  assert.match(dialogBody.innerHTML,/第 1 步（共 2 步）/);
  assert.equal(promptWrap.hidden,true,'the prompt area stays hidden');
  assert.equal(okBtn.hidden,true,'the close-only dialog hides the OK button');
  assert.equal(cancelBtn.textContent,'关闭');
  await queue.shift()();
  assert.match(dialogBody.innerHTML,/第 2 步（共 2 步）/);
  while(queue.length){await queue.shift()()}
  await opening;
  assert.match(host.innerHTML,/已连接/);
  assert.doesNotMatch(host.innerHTML,/must-not-render/);
  assert.equal(closed,1,'successful authorization closes the dialog once');
  assert.equal(polls,2,'application and user phases both keep polling until connected');
})().catch(error=>{console.error(error);process.exitCode=1});
