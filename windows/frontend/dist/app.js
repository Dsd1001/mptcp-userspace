let state = null;
let toastTimer = null;

const $ = (id) => document.getElementById(id);
const appApi = () => window.go?.main?.App;

function call(name, ...args) {
  const api = appApi();
  if (!api || typeof api[name] !== 'function') return Promise.reject(new Error('Windows 后端尚未就绪'));
  return api[name](...args);
}

function showToast(message, error=false) {
  const el = $('toast');
  el.textContent = message || (error ? '操作失败' : '已完成');
  el.classList.remove('hidden', 'error');
  if (error) el.classList.add('error');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => el.classList.add('hidden'), 3600);
}

function formatBytes(value) {
  let n = Number(value || 0);
  const units = ['B','KiB','MiB','GiB','TiB'];
  let i = 0;
  while (Math.abs(n) >= 1024 && i < units.length-1) { n /= 1024; i++; }
  return `${n.toFixed(i === 0 ? 0 : n >= 100 ? 0 : n >= 10 ? 1 : 2)} ${units[i]}`;
}
function formatRate(bps) {
  const mbps = Number(bps || 0) * 8 / 1_000_000;
  return `${mbps.toFixed(mbps >= 100 ? 0 : mbps >= 10 ? 1 : 2)} Mbps`;
}
function esc(text) {
  return String(text ?? '').replace(/[&<>'"]/g, ch => ({'&':'&amp;','<':'&lt;','>':'&gt;',"'":'&#39;','"':'&quot;'}[ch]));
}
function schedulerLabel(mode) {
  return ({auto:'Auto',aggregate:'Aggregate',protect:'Protect',weighted:'Weighted'})[mode] || mode || 'Auto';
}
async function refreshState() {
  try { applyState(await call('GetState')); } catch (e) { showToast(String(e), true); }
}

function applyState(next) {
  state = next;
  $('versionBadge').textContent = `v${next.version || 'dev'}`;
  $('statusText').textContent = next.status || (next.running ? '运行中' : '已停止');
  const dot = $('statusDot');
  dot.className = 'status-dot ' + (next.problem && !next.running ? 'error' : next.running ? 'running' : next.busy ? 'busy' : 'idle');
  $('problemText').textContent = next.problem || '';
  $('problemText').classList.toggle('hidden', !next.problem);

  const tunnel = next.tunnel || {};
  const ev = next.event || {};
  const paths = ev.path_stats || [];
  const active = next.running || next.busy;
  $('tunnelLine').textContent = tunnel.loaded
    ? `${tunnel.name || '隧道'} · ${tunnel.relay_count} 台 Relay · ${(tunnel.entries || []).length} 个落地`
    : '还没有配置。请在下方填写同步地址。';
  $('startStopBtn').textContent = active ? '停止转发' : '启动转发';
  $('startStopBtn').classList.toggle('danger-ghost', active);
  $('startStopBtn').classList.toggle('primary', !active);
  $('startStopBtn').disabled = !active && !tunnel.configured;
  $('syncBtn').disabled = !tunnel.display_tunnel_url;
  $('connectionsValue').textContent = Number(ev.connections || 0).toLocaleString();
  $('sentValue').textContent = formatBytes(ev.sent);
  $('receivedValue').textContent = formatBytes(ev.received);
  $('pathsValue').textContent = paths.length ? `${paths.filter(p => p.connected).length} / ${paths.length}` : '—';
  renderEntries(tunnel, ev, next.running);
  $('tunnelURLLabel').textContent = tunnel.display_tunnel_url || '尚未配置';
  $('landingURLLabel').textContent = tunnel.display_landing_url || '尚未配置';
  $('managedSummary').textContent = tunnel.loaded
    ? `${tunnel.status} · 隧道版本 ${tunnel.tunnel_revision || '—'} · 落地版本 ${tunnel.landing_revision || '—'} · ${tunnel.fetched_at}`
    : tunnel.status || '未配置';
  $('clearBtn').disabled = active || !tunnel.configured;
  $('schedulerStatus').textContent = `调度 ${schedulerLabel(ev.effective_scheduler_mode || tunnel.scheduler_mode)}`;
  $('emptyPaths').classList.toggle('hidden', paths.length > 0);
  $('pathGroups').innerHTML = paths.length ? `<div class="path-list">${paths.map(pathCard).join('')}</div>` : '';
  renderResources(next);
  renderLogs(next.logs || []);
  renderSettings(next);
}

function renderEntries(tunnel, ev, running) {
  const live = Object.fromEntries((ev.entries || []).map(e => [e.route, e]));
  const entries = tunnel.entries || [];
  if (!entries.length) { $('entryList').innerHTML = `<div class="empty-state">${tunnel.loaded ? '这条隧道还没有落地。' : '同步后显示落地列表。'}</div>`; return; }
  $('entryList').innerHTML = entries.map(e => {
    const s = running && e.enabled ? live[e.route] : null;
    const usage = s ? `${s.connections} 个连接 · ↓ ${formatBytes(s.received)} · ↑ ${formatBytes(s.sent)}` : e.enabled ? (running ? '正在打开…' : '未运行') : '已停用';
    return `<div class="managed-profile">
      <input type="checkbox" class="entry-enabled" data-route="${esc(e.route)}" aria-label="启用 ${esc(e.name)}" ${e.enabled ? 'checked' : ''}>
      <div class="managed-profile-main"><div class="managed-profile-title">${esc(e.name)}</div>
        <div class="managed-profile-meta">127.0.0.1:${e.listen_port} · TCP${e.udp ? ' / UDP' : ''} · ${esc(usage)}</div>
        ${s?.last_error ? `<div class="path-reason" title="${esc(s.last_error)}">最近错误：${esc(s.last_error)}</div>` : ''}</div>
      <button class="button secondary compact entry-copy" data-address="127.0.0.1:${e.listen_port}">复制</button></div>`;
  }).join('');
}

function pathCard(p) {
  const role = String(p.role || '').toLowerCase();
  const roleClass = role === 'active' ? 'active' : role === 'probe' ? 'probe' : role === 'learning' ? 'learning' : 'neutral';
  return `<div class="path-card">
    <div class="path-header">
      <span class="path-dot ${p.connected?'online':''}"></span>
      <span class="path-name">${esc(p.id)} · ${esc(p.address || 'Carrier')}</span>
      ${role?`<span class="badge ${roleClass}">${esc(role.toUpperCase())}</span>`:''}
      <span class="path-spacer"></span><span class="path-state">${p.connected?'在线':'重连中'}</span>
    </div>
    <div class="path-metrics">RTT ${Number(p.rtt_ms||0).toFixed(1)} ms · Goodput ${formatRate(p.goodput_bps||0)} · 队列 ${formatBytes(p.queue_bytes)} · 在途 ${formatBytes(p.outstanding_bytes)} · 错误 ${Number(p.errors||0)}</div>
    <div class="path-extra">
      ${p.measured_delivery_bps?`<span>测得 ${formatRate(p.measured_delivery_bps)}</span>`:''}
      ${p.delivery_samples?`<span>样本 ${p.delivery_samples}</span>`:''}
      ${p.dial_attempts?`<span>拨号 ${p.dial_attempts}</span>`:''}
      ${p.budget_bytes?`<span>预算 ${formatBytes(p.budget_bytes)}</span>`:''}
    </div>
    ${(p.role_reason||p.last_error)?`<div class="path-reason">${esc(p.role_reason || p.last_error)}</div>`:''}
  </div>`;
}

function renderResources(s) {
  const r = s.event?.resources || null;
  const streamItems = r ? [
    ['Active Streams', r.active_streams], ['Closing Streams', r.closing_streams], ['Local Connections', r.local_connections],
    ['Opening', r.lifecycle_opening], ['Open Bidirectional', r.lifecycle_open_bidirectional], ['Half Closed', r.lifecycle_half_closed],
    ['Idle > 30s', r.data_idle_over_30s], ['Idle > 5m', r.data_idle_over_5m]
  ] : [];
  const windowItems = r ? [
    ['Pending Frames', `${r.pending_frames||0} / ${r.pending_frame_limit||0}`],
    ['DATA Pending', r.data_pending_frames], ['Control Pending', r.control_pending_frames], ['Window Waiters', r.window_blocked_writers],
    ['Receive Credit', `${formatBytes(r.receive_credit_bytes)} / ${formatBytes(r.receive_credit_limit_bytes)}`],
    ['Receive Allocated', `${formatBytes(r.receive_allocated_bytes)} / ${formatBytes(r.receive_allocated_limit_bytes)}`]
  ] : [];
  $('streamResources').innerHTML = resourceHTML(streamItems);
  $('windowResources').innerHTML = resourceHTML(windowItems);
}
function resourceHTML(items) {
  if (!items.length) return '<div class="inline-note">运行后显示资源状态</div>';
  return items.map(([k,v])=>`<div class="resource-item"><span>${esc(k)}</span><strong>${esc(v ?? 0)}</strong></div>`).join('');
}

function renderLogs(logs) { $('logView').textContent = logs.length ? logs.join('\n') : '尚无日志'; $('logView').scrollTop = $('logView').scrollHeight; }

function renderSettings(s) {
  const settings = s.settings || {};
  $('backgroundResident').checked = !!settings.background_resident;
  $('automaticUpdates').checked = !!settings.automatic_updates;
  $('remoteEnabled').checked = !!s.remote?.enabled;
  if (document.activeElement !== $('remoteServer')) $('remoteServer').value = s.remote?.server || settings.remote_server || '';
  $('remoteStatus').textContent = `${s.remote?.status || '关闭'}${s.remote?.device_id ? ' · '+s.remote.device_id : ''}`;
  $('updateStatus').textContent = s.update?.status || '';
  $('installUpdateBtn').classList.toggle('hidden', !s.update?.available);
  $('installUpdateBtn').textContent = s.update?.version ? `安装 ${s.update.version}` : '安装更新';
}

async function runAction(promise, ok) {
  try { const result = await promise; if (ok) showToast(ok); await refreshState(); return result; }
  catch (e) { showToast(String(e), true); await refreshState(); throw e; }
}

function bind() {
  $('startStopBtn').addEventListener('click', async () => { try { if (state?.running || state?.busy) await runAction(call('Stop'), '已停止'); else await runAction(call('Start'), '正在启动'); } catch {} });
  $('doctorBtn').addEventListener('click', async()=>{ try { const m=await call('Doctor'); showToast(m||'环境正常'); } catch(e){showToast(String(e),true);} });

  $('syncBtn').addEventListener('click',async()=>{try{await runAction(call('SyncProvisioning'),'配置已同步');}catch{}});
  $('saveProvisioningBtn').addEventListener('click',async()=>{const t=$('tunnelURL').value.trim(),l=$('landingURL').value.trim();if(!t&&!l){showToast('请先粘贴同步地址',true);return;}try{await call('SetProvisioningURLs',t,l);$('tunnelURL').value='';$('landingURL').value='';await runAction(call('SyncProvisioning'),'配置已同步');}catch(e){showToast(String(e),true);}});
  $('importBtn').addEventListener('click',()=>$('importFile').click());
  $('importFile').addEventListener('change',async e=>{const file=e.target.files[0];e.target.value='';if(!file)return;try{await runAction(call('ImportTunnel',await file.text()),'配置文件已导入');}catch{}});
  $('clearBtn').addEventListener('click',async()=>{try{await runAction(call('ClearTunnel'),'配置已清除');}catch{}});
  $('entryList').addEventListener('change',async e=>{if(e.target.matches('.entry-enabled'))try{await runAction(call('SetLandingEnabled',e.target.dataset.route,e.target.checked));}catch{}});
  $('entryList').addEventListener('click',e=>{const b=e.target.closest('.entry-copy');if(b)navigator.clipboard.writeText(b.dataset.address).then(()=>showToast('已复制 '+b.dataset.address));});

  $('backgroundResident').addEventListener('change',async e=>{try{await runAction(call('SetBackgroundResident',e.target.checked));}catch{}});
  $('automaticUpdates').addEventListener('change',async e=>{try{await runAction(call('SetAutomaticUpdates',e.target.checked));}catch{}});
  $('checkUpdatesBtn').addEventListener('click',async()=>{try{await runAction(call('CheckForUpdates',true));}catch{}});
  $('installUpdateBtn').addEventListener('click',async()=>{try{await call('InstallUpdate');}catch(e){showToast(String(e),true);}});

  $('saveRemoteBtn').addEventListener('click',async()=>{try{await runAction(call('SetRemoteManagement',$('remoteEnabled').checked,$('remoteServer').value),'远程管理设置已保存');}catch{}});
  $('remoteEnabled').addEventListener('change',async e=>{try{await runAction(call('SetRemoteManagement',e.target.checked,$('remoteServer').value));}catch{}});
  $('pairRemoteBtn').addEventListener('click',async()=>{try{await runAction(call('PairRemoteManagement',$('remoteServer').value,$('pairCode').value),'远程管理已配对');$('pairCode').value='';}catch{}});
  $('unpairRemoteBtn').addEventListener('click',async()=>{try{await runAction(call('UnpairRemoteManagement'),'已解除远程管理配对');}catch{}});

  $('copyLogsBtn').addEventListener('click',()=>navigator.clipboard.writeText($('logView').textContent).then(()=>showToast('日志已复制')));
  $('clearLogsBtn').addEventListener('click',async()=>{await call('ClearLogs');await refreshState();});
}

window.addEventListener('DOMContentLoaded', async () => {
  bind();
  if (window.runtime?.EventsOn) window.runtime.EventsOn('state', (s) => applyState(s));
  await refreshState();
});
