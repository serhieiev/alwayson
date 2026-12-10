import { mountUsage } from './usage.js';
import { renderMarkdown } from './markdown.js';
import { ServiceGraph } from './graph.js';
import { Voice } from './voice.js';

const $ = id => document.getElementById(id);
const el = (tag, text, cls) => {
  const node = document.createElement(tag);
  node.textContent = text;
  if (cls) node.className = cls;
  return node;
};
let selected = '', tab = 'events', config, voice, busy = false, revision = 0;
let selectedIssue = '';
const history = [];
async function api(path) {
  const res = await fetch('/api/' + path);
  if (!res.ok) throw new Error((await res.text()).trim() || 'Request failed');
  return res.json();
}
const setUsageActive = mountUsage();
function selectService(name) {
  const query = name ? '?' + new URLSearchParams({service: name}) : '';
  location.hash = tab + query;
}
const graph = new ServiceGraph(selectService);
function openIssue(id) {
  location.hash = 'issues?' + new URLSearchParams({issue_id: id.toLowerCase()});
}
function formatReply(body, text) {
  body.replaceChildren(renderMarkdown(text, {
    services: graph.services?.map(row => row.service),
    onIssue: openIssue,
    onService: selectService
  }));
}
function renderRecords(page) {
  const box = $('records');
  box.replaceChildren();
  if (!page.total) box.append(el('p', selectedIssue ? `${selectedIssue} was not found in this process.` : (tab === 'events' ? 'No current Events' : 'No open issues in this process') + (selected ? ' for ' + selected : '') + '.', 'hint'));
  for (const r of page.items) {
    const row = el('div', '', 'record');
    const title = tab === 'events' ? r.reason : r.issue_id + ' · ' + r.severity;
    row.append(el('strong', title), el('small', r.object || r.service || ''), el('small', tab === 'events' ? `${r.type} · count ${r.count} · ${r.uid}` : `${r.reason} · ${r.status}`));
    box.append(row);
  }
  if (page.items.length < page.total) box.append(el('p', `Showing ${page.items.length} of ${page.total}`, 'hint'));
}
function updateScope() {
  const scope = selectedIssue || selected;
  $('scope').hidden = !scope;
  $('scope').textContent = scope ? scope + ' ×' : 'Clear filter';
  $('scope').setAttribute('aria-label', 'Clear filter ' + scope);
  graph.select(selected);
}
let recordsRevision = 0;
async function refreshRecords() {
  const current = ++recordsRevision;
  try {
    const params = new URLSearchParams({service: selected});
    if (selectedIssue) { params.set('issue_id', selectedIssue); params.set('status', 'any'); }
    const data = await api(tab + '?' + params);
    if (current === recordsRevision) renderRecords(data);
  } catch (e) {
    if (current === recordsRevision) $('records').replaceChildren(el('p', e.message, 'error'));
  }
}
let healthBusy = false;
async function refreshHealth() {
  if (healthBusy) return;
  healthBusy = true;
  try {
    const page = await api('health');
    const record = page.items[0];
    const counts = page.live?.counts;
    $('open-counts').textContent = counts
      ? `Open issues: ${page.live.open.length} · ${counts.critical} critical · ${counts.warning} warning · ${counts.info} info`
      : '';
    $('health').textContent = record && counts && !page.current
      ? 'Previous summary is stale. Waiting for reflection on the current issues.'
      : record?.summary || 'Awaiting the first completed reflection.';
    const minutes = record ? Math.max(0, Math.floor((Date.now() - Date.parse(record.at)) / 60000)) : 0;
    $('at').textContent = record ? (minutes ? `Updated ${minutes} min ago` : 'Updated just now') : '';
    $('at').title = record?.at || '';
  } catch (e) {
    $('health').textContent = e.message;
    $('open-counts').textContent = '';
    $('at').textContent = '';
  } finally { healthBusy = false; }
}
window.setInterval(() => {
  if (!document.hidden && !$('workspace-page').hidden) refreshHealth();
}, 10000);
async function refresh() {
  const current = ++revision;
  await Promise.all([
    api('services').then(page => {
      if (current === revision) graph.load(page.items);
    }).catch(e => { if (current === revision) graph.error(e.message); }),
    refreshHealth()
  ]);
}
$('refresh').onclick = refresh;
$('records-refresh').onclick = refreshRecords;
$('scope').onclick = () => { location.hash = tab; };

function navigate() {
  const [route, query] = location.hash.slice(1).split('?');
  const records = route === 'events' || route === 'issues';
  const page = records || route === 'usage' ? route : 'workspace';
  const link = $(page + '-link');
  for (const item of link.parentElement.querySelectorAll('a')) item.removeAttribute('aria-current');
  link.setAttribute('aria-current', 'page');
  document.title = link.textContent + ' · Always-on';
  $('workspace-page').hidden = page !== 'workspace';
  $('usage-page').hidden = page !== 'usage';
  $('records-page').hidden = !records;
  setUsageActive(page === 'usage');
  if (records) {
    const params = new URLSearchParams(query);
    tab = route;
    selected = params.get('service') || '';
    selectedIssue = route === 'issues' ? params.get('issue_id') || '' : '';
    updateScope();
    for (const name of ['events', 'issues']) {
      $(name + '-link').hash = name + (selected ? '?' + new URLSearchParams({service: selected}) : '');
    }
    $('records-title').textContent = link.textContent;
    $('records').replaceChildren(el('p', 'Loading…', 'hint'));
    refreshRecords();
  } else if (page === 'workspace') {
    refresh();
  }
}
window.addEventListener('hashchange', navigate);
navigate();
function line(label, text) {
  $('history').querySelector('.intro')?.remove();
  const item = el('div', '', 'line'), body = el('div', text);
  item.append(el('b', label), body); $('history').append(item); item.scrollIntoView({block:'nearest'});
  return body;
}
function tool(name) {
  $('history').append(el('div', '↳ ' + name, 'tool'));
  $('history').scrollTop = $('history').scrollHeight;
}
function controls() {
  $('send').disabled = !config?.gemini || busy || !!voice || !$('question').value.trim();
  $('mic').disabled = !config?.gemini || busy;
  $('mic-label').textContent = voice?.ready ? 'Stop voice' : voice ? 'Cancel voice' : 'Start voice';
  $('mic').classList.toggle('listening', !!voice?.ready);
  $('mic').setAttribute('aria-pressed', String(!!voice));
}
function status(text) { $('status').textContent = text; }
$('question').oninput = controls;
$('example').onclick = () => { $('question').value = 'Who owns lab-checkout, and what tier is it?'; controls(); $('question').focus(); };
$('question').onkeydown = e => { if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); if (!$('send').disabled) $('chat').requestSubmit(); } };
$('chat').onsubmit = async e => {
  e.preventDefault(); if ($('send').disabled) return;
  const question = $('question').value.trim();
  busy = true; $('question').value = ''; controls(); status('Checking workspace…'); line('You',question);
  const messages = [...history.slice(-18), {role:'user',text:question}];
  let answer = '', body, finished = false;
  try {
    const res = await fetch('/api/chat',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({messages})});
    if (!res.ok) throw new Error(await res.text());
    const reader = res.body.getReader(), decoder = new TextDecoder();
    let pending = '';
    for (;;) {
      const {value,done} = await reader.read();
      pending += decoder.decode(value,{stream:!done});
      const frames = pending.split('\n\n'); pending = frames.pop();
      for (const frame of frames) {
        const data = frame.split('\n').find(l => l.startsWith('data: '));
        if (!data) continue;
        const ev = JSON.parse(data.slice(6));
        if (ev.type === 'tool') tool(ev.name);
        if (ev.type === 'text') {
          if (!body) body = line('Assistant','');
          answer += ev.text; body.textContent = answer; $('history').scrollTop = $('history').scrollHeight;
        }
        if (ev.type === 'error') throw new Error(ev.text);
        if (ev.type === 'done') finished = true;
      }
      if (done) break;
    }
    if (!finished) throw new Error('Chat stream closed before the answer finished.');
    if (body) formatReply(body, answer);
    history.push(messages.at(-1),{role:'model',text:answer});
    history.splice(0,Math.max(0,history.length-18)); status(config.chat_model);
  } catch (err) { status(err.message); $('question').value ||= question; }
  finally { busy = false; controls(); }
};
$('mic').onclick = async () => {
  if (voice) { voice.stop(); return; }
  let transcript, transcriptRole, voiceError = '';
  function finishTranscript() {
    if (transcript && transcriptRole === 'model') formatReply(transcript, transcript.textContent);
    transcript = null;
  }
  const session = new Voice({
    onReady: () => { controls(); status('Listening… tap Stop voice to end.'); },
    onTranscript: (role,text) => {
      if (!transcript || transcriptRole !== role) {
        finishTranscript();
        transcript = line(role === 'user' ? 'You · voice' : 'Assistant · voice','');
      }
      transcriptRole = role; transcript.append(document.createTextNode(text)); $('history').scrollTop = $('history').scrollHeight;
    },
    onTool:tool, onTurn:finishTranscript,
    onError: msg => { voiceError = msg; status(msg); },
    onClose: () => {if (voice === session) { finishTranscript(); voice = null; controls(); status(voiceError || 'Voice stopped'); }}
  });
  voice = session; controls(); status('Connecting microphone…');
  try { await session.start(); } catch (err) { voiceError = err.message; session.stop(); }
};
window.addEventListener('pagehide',() => voice?.stop());
controls();
try {
  config = await api('config');
  $('workspace').textContent = config.workspace; $('reader').textContent = config.reader;
  status(config.gemini ? config.chat_model : 'Start with --gemini to use chat and voice.');
  controls();
} catch (err) { status(err.message); }
