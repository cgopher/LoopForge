// Local snapshots, not SkillHub subscriptions: preview never writes or runs code.
const SKILL_IMPORT_ZIP_MAX_BYTES=64*1024*1024;
const SKILL_IMPORT_ID_RE=/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;

function skillImportProjectWritable(){
  if(!state.projectFilter)return false;
  // currentProject() lives in app.js, which loads last; the entry is only
  // rendered after every page script has run.
  const p=currentProject();
  if(!p||p.restricted)return false;
  if(!state.authRequired||!state.currentUser||isPlatformAdmin())return true;
  const uid=Number(state.currentUser.id),members=p.members||[];
  return (!p.ownerId&&!members.length)||Number(p.ownerId)===uid||members.some(m=>Number(m.userId)===uid&&String(m.role||'').toLowerCase()!=='viewer');
}
function skillImportListContext(){
  return state.assetType==='skills'&&state.skillScope==='project'&&!state.selectedAsset&&(!state.currentView||state.currentView==='skills')&&skillImportProjectWritable();
}
function skillImportIdentity(){return `${!!state.authRequired}:${state.currentUser?.id||''}`}
function skillImportContextCurrent(m){
  return state.skillImportModal===m&&m.projectId===state.projectFilter&&m.identity===skillImportIdentity()&&skillImportListContext();
}
function skillImportRequestCurrent(m,request){return skillImportContextCurrent(m)&&m.request===request}

function skillImportSyncChrome(){
  const btn=$('#importSkill');
  if(btn){btn.hidden=!skillImportListContext();btn.onclick=()=>openSkillImport(btn)}
  const m=state.skillImportModal;
  if(m&&!skillImportContextCurrent(m))closeSkillImport({force:true,restoreFocus:false});
  const host=$('#skillImportModal'),view=$('#assetsView');
  if(!host||host.dataset.bound)return;
  host.dataset.bound='true';
  host.addEventListener('cancel',e=>{e.preventDefault();closeSkillImport()});
  host.addEventListener('close',()=>{if(state.skillImportModal&&!host.open)closeSkillImport({force:true})});
  // A native modal provides inert background, Tab containment and top-layer focus.
  let backdropDown=false;
  host.addEventListener('pointerdown',e=>{backdropDown=e.target===host});
  host.addEventListener('click',e=>{
    if(e.target===host&&backdropDown){
      const r=host.getBoundingClientRect();
      if(e.clientX<r.left||e.clientX>r.right||e.clientY<r.top||e.clientY>r.bottom)closeSkillImport();
    }
    backdropDown=false;
  });
  // Leaving assets does not necessarily call renderAssets (e.g. browser Back).
  if(view&&typeof MutationObserver!=='undefined')new MutationObserver(()=>{
    if(state.skillImportModal&&!view.classList.contains('active'))closeSkillImport({force:true,restoreFocus:false});
  }).observe(view,{attributes:true,attributeFilter:['class']});
}

function skillImportFormHTML(m){
  return `<form class="skill-import-form" novalidate autocomplete="off">
    <header class="skill-import-head"><div><h2 id="skillImportTitle">导入技能包</h2><p id="skillImportIntro">先预览文件，再确认保存到项目 <strong data-i18n-skip>${escapeHTML(m.projectName)}</strong>。</p></div><button id="skillImportClose" type="button" class="button icon-only" aria-label="关闭导入">${huiIcon('close')}</button></header>
    <div class="skill-import-body">
      <fieldset class="skill-import-kind"><legend>导入来源</legend><label><input type="radio" name="skillImportKind" value="zip" checked>ZIP 文件</label><label><input type="radio" name="skillImportKind" value="github">GitHub 仓库</label></fieldset>
      <div id="skillImportZipPane" class="skill-import-field">
        <label for="skillImportChooseZip">技能包 ZIP</label><div class="skill-import-file-pick"><button id="skillImportChooseZip" class="button" type="button" aria-describedby="skillImportZipHint">${huiIcon('paperclip')}选择 ZIP 文件</button><span id="skillImportFilename" data-i18n-skip>未选择文件</span></div>
        <input id="skillImportFile" type="file" accept=".zip,application/zip" aria-label="技能包 ZIP 文件" hidden>
        <p id="skillImportZipHint" class="skill-import-hint">仅支持 ZIP，最大 64 MiB。包内需要包含 SKILL.md，可含 scripts/、references/ 等目录。</p>
      </div>
      <div id="skillImportGithubPane" hidden>
        <div class="skill-import-field"><label for="skillImportURL">GitHub 地址</label><input id="skillImportURL" class="asset-input" type="url" placeholder="https://github.com/owner/repo" aria-describedby="skillImportGithubHint" spellcheck="false"><p id="skillImportGithubHint" class="skill-import-hint">公开仓库地址或 tree 子目录地址；也可以把 GitHub 地址发到 AI 对话，由当前配置的助手协助导入。</p></div>
        <div class="skill-import-field"><label for="skillImportRef">分支、标签或 commit <small>可选</small></label><input id="skillImportRef" class="asset-input is-mono" placeholder="留空使用仓库默认分支" spellcheck="false"></div>
      </div>
      <div class="skill-import-field"><label for="skillImportPath">技能目录 <small>可选</small></label><input id="skillImportPath" class="asset-input is-mono" placeholder="留空自动查找，如 skills/my-skill" aria-describedby="skillImportPathHint" spellcheck="false"><p id="skillImportPathHint" class="skill-import-hint">相对于包或仓库根目录；发现多个技能时，需在预览中明确选择一个。</p></div>
      <p id="skillImportSourceError" class="skill-import-error" role="alert" hidden></p>
      <section id="skillImportPreview" class="skill-import-preview" aria-label="只读技能预览" hidden></section>
      <fieldset id="skillImportMetadata" class="skill-import-metadata" hidden><legend>导入后信息</legend>
        <div class="skill-import-fields"><div class="skill-import-field"><label for="skillImportID">技能标识</label><input id="skillImportID" class="asset-input is-mono" maxlength="64" aria-describedby="skillImportIDHint skillImportMetadataError" spellcheck="false"><p id="skillImportIDHint" class="skill-import-hint">1–64 位，以字母或数字开头，可含 . _ -；不会覆盖已有技能。</p></div>
        <div class="skill-import-field"><label for="skillImportName">技能名称</label><input id="skillImportName" class="asset-input" aria-describedby="skillImportNameHint skillImportMetadataError"><p id="skillImportNameHint" class="skill-import-hint">最多 100 个字符。</p></div></div>
        <div class="skill-import-field"><label for="skillImportDescription">描述</label><textarea id="skillImportDescription" class="asset-input" rows="3" aria-describedby="skillImportDescriptionHint skillImportMetadataError"></textarea><p id="skillImportDescriptionHint" class="skill-import-hint">可选，最多 4000 个字符。</p></div><p id="skillImportMetadataError" class="skill-import-error" role="alert" hidden></p>
      </fieldset>
      <p class="skill-import-notice">预览不会保存或执行任何代码。确认导入会保留完整技能包，保存为可编辑快照，不会执行安装脚本、自动绑定角色或共享。技能需要的依赖仍须在执行环境中配置。</p>
      <p id="skillImportError" class="skill-import-error" role="alert" data-i18n-skip hidden></p>
      <p id="skillImportStatus" class="skill-import-status" role="status" aria-live="polite"></p>
    </div>
    <footer class="skill-import-actions"><button id="skillImportCancel" type="button" class="button">取消</button><div><button id="skillImportPreviewButton" type="button" class="button primary">预览技能</button><button id="skillImportConfirm" type="button" class="button" disabled>确认导入</button></div></footer>
  </form>`;
}

function openSkillImport(opener=document.activeElement){
  skillImportSyncChrome();
  if(!skillImportListContext()||state.skillImportModal)return false;
  const host=$('#skillImportModal');if(!host)return false;
  const p=state.data.projects.find(p=>p.id===state.projectFilter);
  const m={projectId:p.id,projectName:p.name||p.id,identity:skillImportIdentity(),opener,kind:'zip',file:null,url:'',ref:'',path:'',preview:null,candidateIndex:-1,id:'',name:'',description:'',busy:'',error:'',request:0,controller:null,sourceTouched:false};
  state.skillImportModal=m;
  host.innerHTML=skillImportFormHTML(m);
  host.querySelector('form').onsubmit=e=>e.preventDefault(); // Only an explicit confirm-button activation imports.
  $('#skillImportClose').onclick=()=>closeSkillImport();
  $('#skillImportCancel').onclick=()=>closeSkillImport();
  $('#skillImportChooseZip').onclick=()=>$('#skillImportFile').click();
  $('#skillImportPreviewButton').onclick=()=>previewSkillImport();
  $('#skillImportConfirm').onclick=()=>confirmSkillImport();
  host.querySelectorAll('[name="skillImportKind"]').forEach(el=>el.onchange=()=>{if(el.checked)changeSkillImportSource('kind',el.value)});
  $('#skillImportFile').onchange=e=>{const file=e.target.files?.[0];if(file)changeSkillImportSource('file',file,true)};
  for(const [key,id] of [['url','skillImportURL'],['ref','skillImportRef'],['path','skillImportPath']]){
    $('#'+id).oninput=e=>changeSkillImportSource(key,e.target.value);
    $('#'+id).onchange=()=>{m.sourceTouched=true;skillImportRefresh(m)};
  }
  for(const [key,id] of [['id','skillImportID'],['name','skillImportName'],['description','skillImportDescription']]){
    $('#'+id).oninput=e=>{if(m.busy==='import')return;m[key]=e.target.value;m.error='';skillImportRefresh(m)};
  }
  $('#skillImportPreview').onchange=e=>{if(e.target.name==='skillImportCandidate'&&e.target.checked)selectSkillImportCandidate(Number(e.target.value))};
  skillImportRefresh(m);
  host.showModal();
  $('#skillImportChooseZip').focus();
  return true;
}
function closeSkillImport({force=false,restoreFocus=true}={}){
  const m=state.skillImportModal;
  if(!m||(!force&&m.busy==='import'))return false;
  state.skillImportModal=null;
  m.request++;m.controller?.abort();m.controller=null;
  const host=$('#skillImportModal');
  if(host?.open)host.close();
  if(host)host.innerHTML='';
  if(restoreFocus&&m.opener?.isConnected)m.opener.focus();
  return true;
}
function changeSkillImportSource(key,value,touched=false){
  const m=state.skillImportModal;
  if(!m||m.busy==='import'||!['kind','file','url','ref','path'].includes(key))return;
  if(key==='kind'&&!['zip','github'].includes(value))return;
  if(m[key]===value)return;
  m[key]=value;m.sourceTouched=touched;
  m.request++;m.controller?.abort();m.controller=null;m.busy='';m.error='';
  m.preview=null;m.candidateIndex=-1;m.id='';m.name='';m.description='';
  renderSkillImportPreview(m);
  skillImportRefresh(m);
}
function skillImportSourceProblem(m){
  if(m.kind==='zip'){
    if(!m.file)return '请选择 ZIP 文件。';
    if(!/\.zip$/i.test(m.file.name||''))return '仅支持 ZIP 文件，请重新选择。';
    if(!m.file.size)return 'ZIP 文件为空，请重新选择。';
    if(m.file.size>SKILL_IMPORT_ZIP_MAX_BYTES)return 'ZIP 文件超过 64 MiB，请缩小技能包后重试。';
  }else{
    if(!m.url.trim())return '请输入公开 GitHub 仓库地址。';
    try{
      const u=new URL(m.url.trim());
      if(u.protocol!=='https:'||u.hostname!=='github.com'||u.username||u.password||u.port||u.pathname.split('/').filter(Boolean).length<2)return '请使用 https://github.com/owner/repo 或其 tree 子目录地址。';
    }catch{return '请输入有效的 GitHub 地址。'}
  }
  return '';
}
function skillImportCandidate(m){return m.preview?.candidates[m.candidateIndex]||null}
function skillImportMetadataProblem(m){
  if(!skillImportCandidate(m))return '请先预览并选择要导入的技能。';
  if(!SKILL_IMPORT_ID_RE.test(m.id.trim()))return '标识需为 1–64 位，以字母或数字开头，仅含字母、数字、.、_、-。';
  if((state.data?.skills||[]).some(s=>s.id===m.id.trim()))return '该标识已存在，请更换标识；导入不会覆盖已有技能。';
  if(!m.name.trim()||[...m.name.trim()].length>100)return '名称不能为空，且最多 100 个字符。';
  if([...m.description].length>4000)return '描述最多 4000 个字符。';
  return '';
}
function skillImportRefresh(m){
  if(state.skillImportModal!==m)return;
  const busy=!!m.busy,selected=skillImportCandidate(m),sourceProblem=skillImportSourceProblem(m),metadataProblem=skillImportMetadataProblem(m);
  $('#skillImportZipPane').hidden=m.kind!=='zip';$('#skillImportGithubPane').hidden=m.kind!=='github';
  $('#skillImportFilename').textContent=m.file?`${m.file.name} · ${fmtBytes(m.file.size)}`:'未选择文件';
  $('#skillImportMetadata').hidden=!selected;
  for(const [id,text] of [['skillImportSourceError',m.sourceTouched?sourceProblem:''],['skillImportMetadataError',selected?metadataProblem:''],['skillImportError',m.error]]){
    const el=$('#'+id);el.textContent=text;el.hidden=!text;
  }
  const host=$('#skillImportModal');host.setAttribute('aria-busy',String(busy));
  host.querySelectorAll('input,textarea').forEach(el=>el.disabled=busy);
  $('#skillImportChooseZip').disabled=busy;
  $('#skillImportClose').disabled=m.busy==='import';$('#skillImportCancel').disabled=m.busy==='import';
  const preview=$('#skillImportPreviewButton'),confirm=$('#skillImportConfirm');
  preview.disabled=busy||!!sourceProblem;preview.textContent=m.busy==='preview'?'正在预览…':m.preview?'重新预览':'预览技能';preview.classList.toggle('primary',!m.preview);
  confirm.disabled=busy||!!sourceProblem||!!metadataProblem;confirm.textContent=m.busy==='import'?'正在导入…':'确认导入';confirm.classList.toggle('primary',!!m.preview);
  $('#skillImportStatus').textContent=m.busy==='preview'?'正在读取并检查技能包，可取消预览。':m.busy==='import'?'正在保存技能，请等待，避免重复提交。':m.preview?(selected?'预览完成。请检查文件和信息，再确认导入。':'预览完成。发现多个技能，请明确选择一个后再确认导入。'):'';
}

function skillImportPreviewHTML(m){
  if(!m.preview)return '';
  const {source,candidates}=m.preview,selected=skillImportCandidate(m);
  const origin=source.kind==='github'?`<span data-i18n-skip>${escapeHTML(source.url)}</span><code data-i18n-skip>${escapeHTML(source.commit)}</code>`:`<span data-i18n-skip>${escapeHTML(source.filename||m.file?.name||'ZIP')}</span>`;
  return `<h3>只读预览</h3><p class="skill-import-source">${origin}</p><fieldset class="skill-import-candidates"><legend>${candidates.length>1?'选择一个技能':'已找到技能'}</legend>${candidates.map((c,i)=>`<label class="skill-import-candidate"><input type="radio" name="skillImportCandidate" value="${i}" ${m.candidateIndex===i?'checked':''}><span><strong data-i18n-skip>${escapeHTML(c.name||c.suggestedId||c.path)}</strong><code data-i18n-skip>${escapeHTML(c.path)}</code><span>${c.fileCount} 个文件 · ${fmtBytes(c.totalBytes)}</span>${c.description?`<small data-i18n-skip>${escapeHTML(c.description)}</small>`:''}</span></label>`).join('')}</fieldset>${selected?`<div class="skill-import-package"><h4>完整技能包 <span>${selected.fileCount} 个文件 · ${fmtBytes(selected.totalBytes)}</span></h4><ul class="skill-import-files" tabindex="0" aria-label="将保留的包内文件">${selected.files.map(f=>`<li><code data-i18n-skip>${escapeHTML(f.path)}</code><span>${fmtBytes(f.size)}</span></li>`).join('')}</ul></div>`:''}`;
}
function renderSkillImportPreview(m){
  const el=$('#skillImportPreview');el.hidden=!m.preview;el.innerHTML=skillImportPreviewHTML(m);
  for(const [key,id] of [['id','skillImportID'],['name','skillImportName'],['description','skillImportDescription']])$('#'+id).value=m[key];
}
function selectSkillImportCandidate(index){
  const m=state.skillImportModal;
  if(!m||m.busy||!Number.isInteger(index)||!m.preview?.candidates[index])return false;
  if(index===m.candidateIndex)return true;
  const c=m.preview.candidates[index];m.candidateIndex=index;m.id=c.suggestedId||'';m.name=c.name||c.suggestedId||'';m.description=c.description||'';m.error='';
  renderSkillImportPreview(m);skillImportRefresh(m);
  // Replacing the radio group would otherwise lose keyboard focus to the body.
  $('#skillImportPreview').querySelector(`[name="skillImportCandidate"][value="${index}"]`)?.focus();
  return true;
}
function skillImportCheckedPreview(data,m){
  if(data?.source?.kind!==m.kind||!Array.isArray(data.candidates)||!data.candidates.length)throw new Error('未找到可导入的技能，请检查包内是否包含 SKILL.md。');
  if(m.kind==='github'&&(!data.source.url||!/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/i.test(data.source.commit||'')))throw new Error('预览未返回固定的 GitHub commit，请重新预览后再导入。');
  const candidates=data.candidates.map(c=>{
    if(!c||typeof c.path!=='string'||!Array.isArray(c.files)||!c.files.length||c.files.some(f=>!f||typeof f.path!=='string'))throw new Error('技能预览不完整，请重新预览。');
    return {...c,name:String(c.name||''),description:String(c.description||''),suggestedId:String(c.suggestedId||''),fileCount:c.files.length,totalBytes:Math.max(0,Number(c.totalBytes)||0),files:c.files.map(f=>({path:f.path,size:Math.max(0,Number(f.size)||0)}))};
  });
  return {source:{...data.source},candidates};
}
function skillImportBody(m,confirm=false){
  const candidate=skillImportCandidate(m),path=confirm?candidate.path:m.path.trim();
  if(m.kind==='zip'){
    const body=new FormData();body.append('projectId',m.projectId);body.append('file',m.file);
    if(path)body.append('path',path);
    if(confirm){body.append('id',m.id.trim());body.append('name',m.name.trim());body.append('description',m.description)}
    return body;
  }
  // Confirm exactly the previewed commit, never a branch that may have moved.
  const body={projectId:m.projectId,url:confirm?m.preview.source.url:m.url.trim()};
  const ref=confirm?m.preview.source.commit:m.ref.trim();if(ref)body.ref=ref;
  if(path)body.path=path;
  if(confirm)Object.assign(body,{id:m.id.trim(),name:m.name.trim(),description:m.description});
  return body;
}
async function previewSkillImport(){
  const m=state.skillImportModal;
  if(!m||m.busy)return;
  if(!skillImportContextCurrent(m)){closeSkillImport({force:true,restoreFocus:false});return}
  m.sourceTouched=true;
  if(skillImportSourceProblem(m)){skillImportRefresh(m);return}
  const request=++m.request,controller=new AbortController();m.controller=controller;m.busy='preview';m.error='';
  m.preview=null;m.candidateIndex=-1;renderSkillImportPreview(m);skillImportRefresh(m);
  try{
    const data=await api('/api/skills/import/preview',{method:'POST',body:skillImportBody(m),signal:controller.signal});
    if(!skillImportRequestCurrent(m,request))return;
    m.preview=skillImportCheckedPreview(data,m);
    if(m.preview.candidates.length===1){const c=m.preview.candidates[0];m.candidateIndex=0;m.id=c.suggestedId;m.name=c.name||c.suggestedId;m.description=c.description}
    renderSkillImportPreview(m);
  }catch(e){if(skillImportRequestCurrent(m,request))m.error=e.message||'预览失败，请稍后重试。'}
  finally{
    if(skillImportRequestCurrent(m,request)){m.busy='';m.controller=null;skillImportRefresh(m)}
    else if(state.skillImportModal===m&&!skillImportContextCurrent(m))closeSkillImport({force:true,restoreFocus:false});
  }
}
async function confirmSkillImport(){
  const m=state.skillImportModal;
  if(!m||m.busy)return;
  if(!skillImportContextCurrent(m)){closeSkillImport({force:true,restoreFocus:false});return}
  const problem=skillImportSourceProblem(m)||skillImportMetadataProblem(m);
  if(problem){m.error=problem;skillImportRefresh(m);return}
  const request=++m.request,controller=new AbortController();m.controller=controller;m.busy='import';m.error='';skillImportRefresh(m);
  try{
    const data=await api('/api/skills/import',{method:'POST',body:skillImportBody(m,true),signal:controller.signal});
    if(!skillImportRequestCurrent(m,request))return;
    const skill=data?.skill;
    if(!skill?.id||skill.projectId!==m.projectId)throw new Error('导入响应不完整，请刷新项目技能列表确认结果。');
    const list=state.data.skills||[];
    state.data.skills=[...list.filter(s=>s.id!==skill.id),skill];
    closeSkillImport({force:true,restoreFocus:false});
    state.skillScope='project';state.assetQuery='';
    toast('技能已导入');
    await openAssetDetail(skill.id);
  }catch(e){if(skillImportRequestCurrent(m,request))m.error=e.message||'导入失败，请稍后重试。'}
  finally{
    if(skillImportRequestCurrent(m,request)){m.busy='';m.controller=null;skillImportRefresh(m)}
    else if(state.skillImportModal===m&&!skillImportContextCurrent(m))closeSkillImport({force:true,restoreFocus:false});
  }
}
