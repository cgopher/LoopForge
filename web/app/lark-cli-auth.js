// 云端 lark-cli 首次配置。授权进程归执行机器所有，页面仅轮询公开状态。
function cloudLarkPhaseText(flow={}){
  return ({
    starting:'正在准备云端授权环境…',
    awaiting_app_registration:'第 1 步（共 2 步）：创建并绑定飞书应用',
    awaiting_user_authorization:'第 2 步（共 2 步）：授权读取你的飞书文档',
    connected:'已连接',
    expired:'授权已过期，请重新连接',
    failed:'连接失败，请重试',
    cancelled:'已取消，可重新连接',
    disconnected:'尚未连接',
  })[flow.phase]||'尚未连接';
}
function cloudLarkSafeURL(flow={}){
  try{const u=new URL(flow.verificationUri||'');return u.protocol==='https:'?u.href:''}catch{return ''}
}
function cloudLarkQR(flow={}){
  const qr=String(flow.qrDataUrl||'');
  return /^data:image\/png;base64,[a-zA-Z0-9+/=]+$/.test(qr)?qr:'';
}
function cloudLarkPanelHTML(flow={}){
  const connected=flow.phase==='connected'||(flow.available&&flow.identity==='user');
  const pending=['starting','awaiting_app_registration','awaiting_user_authorization'].includes(flow.phase);
  const person=flow.userName?` · ${escapeHTML(flow.userName)}`:'';
  return `<section class="asst-panel cloud-lark-panel" aria-labelledby="cloudLarkTitle"><header class="asst-panel-head"><h2 id="cloudLarkTitle">云端飞书</h2><p>为当前账号的云端新对话准备 lark-cli 文档访问授权；不改变个人执行机器的设置。</p></header>
    <div class="cloud-lark-status-row"><div><b>${connected?'已连接'+person:escapeHTML(cloudLarkPhaseText(flow))}</b><small>${connected?'后续使用云端执行环境的新对话会自动复用当前授权。':'使用系统浏览器或手机扫码完成，无需内置浏览器；凭据只保存在云端执行环境。'}</small></div>
    <div class="cloud-lark-actions">${pending?'<button type="button" class="button ghost small" data-cloud-lark-open>查看授权</button>':`<button type="button" class="button ghost small" data-cloud-lark-connect>${connected?'重新授权':'连接飞书'}</button>`}${connected?'<button type="button" class="button ghost small" data-cloud-lark-test>检查状态</button>':''}</div></div>
    ${connected?'':`<details class="cloud-lark-existing"${flow.phase==='failed'?' open':''}><summary>已有飞书应用？直接填 App ID 和 Secret</summary>
      <p>应用已开通文档权限时用它授权，不会新建应用。Secret 只用于本次连接，保存在云端执行环境，不写入平台数据库。</p>
      <div class="cloud-lark-existing-grid"><label>App ID<input type="text" data-cloud-lark-appid placeholder="cli_xxxxxxxxxxxxxxxx" autocomplete="off" spellcheck="false"></label>
      <label>App Secret<input type="password" data-cloud-lark-secret placeholder="应用凭证 Secret" autocomplete="new-password"></label></div>
      <button type="button" class="button ghost small" data-cloud-lark-connect-existing>用已有应用连接</button></details>`}
    ${(flow.phase==='failed'||flow.phase==='expired')?'<p class="cloud-lark-reset-row"><button type="button" class="button ghost small" data-cloud-lark-reset>重置云端飞书配置</button><small>清掉云端保存的应用与授权后重新连接。</small></p>':''}
    <p class="asst-field-error" data-cloud-lark-error role="alert" hidden></p></section>`;
}
function cloudLarkDialogHTML(flow={}){
  const url=cloudLarkSafeURL(flow),qr=cloudLarkQR(flow),pending=['starting','awaiting_app_registration','awaiting_user_authorization'].includes(flow.phase);
  if(flow.phase==='failed'||flow.phase==='expired')return `<p role="alert">${escapeHTML(flow.error||cloudLarkPhaseText(flow))}</p><p>关闭后可重新发起连接。</p>`;
  return `<p><b>${escapeHTML(cloudLarkPhaseText(flow))}</b></p>
    ${url?`<p>在外部浏览器打开链接并完成确认；也可以用手机扫描下方二维码。</p><p><a class="button ghost small" href="${escapeHTML(url)}" target="_blank" rel="noopener noreferrer" data-cloud-lark-link>打开飞书授权页 ↗</a></p>`:'<p>正在获取授权地址，通常只需要几秒。</p>'}
    ${qr?`<img class="cloud-lark-qr" src="${qr}" alt="飞书授权二维码">`:''}
    ${flow.userCode?`<p class="cloud-lark-user-code">授权码：<code>${escapeHTML(flow.userCode)}</code></p>`:''}
    ${pending?'<p class="cloud-lark-dialog-status" role="status">在飞书完成确认后，此页面会自动更新。关闭此窗口不会取消云端授权。</p>':''}`;
}

async function mountCloudLarkPanel(host){
  if(!host)return;
  const actor=Number(state.currentUser?.id);
  let flow={},pollTimer=null,seq=0,dialogOpen=false;
  const active=()=>host.isConnected&&Number(state.currentUser?.id)===actor;
  const reportError=error=>{
    const node=host.querySelector('[data-cloud-lark-error]');if(!active())return;
    if(node){node.hidden=!error;node.textContent=error?.message||''}
    if(error)toast(error.message,'err');
  };
  const paint=()=>{if(active())host.innerHTML=cloudLarkPanelHTML(flow)};
  const updateDialog=()=>{
    const body=document.querySelector('#confirmMessage');
    if(dialogOpen&&body?.closest('#confirmModal')?.classList.contains('open'))body.innerHTML=cloudLarkDialogHTML(flow);
  };
  const stop=()=>{seq++;clearTimeout(pollTimer);pollTimer=null};
  const poll=async expected=>{
    if(expected!==seq||!active())return;
    try{
      const next=await api('/api/assistant/cloud-lark?flowId='+encodeURIComponent(flow.flowId||''),{silent:true});
      if(expected!==seq||!active())return;
      flow=next;paint();updateDialog();
      if(flow.phase==='connected'){
        const closeThisDialog=dialogOpen;
        stop();dialogOpen=false;
        if(closeThisDialog&&document.querySelector('#confirmModal')?.classList.contains('open'))confirmPromiseResolve?.(false);
        toast('云端飞书已连接，后续新对话将自动复用授权','ok');return;
      }
      if(['failed','expired','cancelled','disconnected'].includes(flow.phase)){stop();updateDialog();return}
      pollTimer=setTimeout(()=>poll(expected),1500);
    }catch(error){
      if(expected!==seq)return;
      flow={...flow,phase:'failed',error:error.message};updateDialog();paint();stop();
    }
  };
  const startPolling=()=>{stop();const expected=seq;pollTimer=setTimeout(()=>poll(expected),0)};
  const open=async()=>{
    dialogOpen=true;
    updateDialog();
    startPolling();
    await afOpenDialog(()=>{
      const close=$('#confirmCancelBtn'),title=$('#confirmTitle'),message=$('#confirmMessage');
      // 复用平台确认弹层；其中没有输入区，也不提供「确定」，只保留关闭。
      const promptWrap=$('#confirmPromptWrap');if(promptWrap)promptWrap.hidden=true;
      const ok=$('#confirmOkBtn');if(ok){ok.hidden=true;ok.textContent='确定'}
      if(title)title.textContent='连接云端飞书';
      if(close)close.textContent='关闭';
      if(message)message.innerHTML=cloudLarkDialogHTML(flow);
      return {focus:close||undefined};
    });
    dialogOpen=false;
  };
  const connect=async(credentials)=>{
    try{
      const body=credentials?JSON.stringify(credentials):'{}';
      const next=await api('/api/assistant/cloud-lark/flows',{method:'POST',body});
      if(!active())return;
      flow=next;paint();await open();
    }catch(error){reportError(error)}
  };
  host.addEventListener('click',async event=>{
    const button=event.target.closest('button');if(!button)return;
    if(button.matches('[data-cloud-lark-open]'))await open();
    if(button.matches('[data-cloud-lark-connect]'))await connect();
    if(button.matches('[data-cloud-lark-reset]')){
      const ok=await afConfirm({title:'重置云端飞书配置',message:'会删除云端执行环境里保存的应用配置与授权，之后需要重新连接。',confirmText:'重置',danger:true});
      if(!ok)return;
      try{flow=await api('/api/assistant/cloud-lark/reset',{method:'POST',body:'{}'});paint();toast('已重置，可重新连接','ok')}catch(error){reportError(error)}
    }
    if(button.matches('[data-cloud-lark-connect-existing]')){
      const appId=String(host.querySelector('[data-cloud-lark-appid]')?.value||'').trim();
      const appSecret=String(host.querySelector('[data-cloud-lark-secret]')?.value||'').trim();
      if(!appId||!appSecret){reportError(new Error('请填写 App ID 和 App Secret'));return}
      await connect({appId,appSecret,brand:'feishu'});
      const secretInput=host.querySelector('[data-cloud-lark-secret]');if(secretInput)secretInput.value='';
    }
    if(button.matches('[data-cloud-lark-test]')){
      try{flow=await api('/api/assistant/cloud-lark/test',{method:'POST',body:'{}'});paint();toast(flow.phase==='connected'?'云端授权仍可用':'需要重新连接飞书',flow.phase==='connected'?'ok':'err')}catch(error){reportError(error)}
    }
  });
  try{flow=await api('/api/assistant/cloud-lark',{silent:true});if(active())paint()}catch(error){if(active()){flow={phase:'failed',error:error.message};paint()}}
}
