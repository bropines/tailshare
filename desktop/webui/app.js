'use strict';
const token = location.hash.slice(1);
history.replaceState(null, '', '/');
const el = id => document.getElementById(id);
let peers = [], last = '', busy = false, epoch = 0, timer;
const messages = {
  title: ['TailShare · Share', 'TailShare · Обмен'],
  local: ['Local session', 'Локальный сеанс'],
  language: ['Language', 'Язык'],
  auto: ['System', 'Как в системе'],
  send: ['Send', 'Отправить'],
  trusted: ['Trusted device', 'Доверенное устройство'],
  pair: ['Pair devices in the TailShare app.', 'Сопряжение доступно в приложении TailShare.'],
  kind: ['Type', 'Тип'],
  text: ['Text', 'Текст'],
  link: ['Link', 'Ссылка'],
  message: ['Message', 'Сообщение'],
  review: ['Review and send', 'Проверить и отправить'],
  inbox: ['Incoming', 'Входящие'],
  received: ['Received', 'Получено'],
  privacy: ['Keep this address private. Anyone with the full link can use this session to exchange messages, preview shared files and run diagnostics.',
            'Не публикуйте этот адрес. Любой, у кого есть полная ссылка, может обмениваться сообщениями, просматривать общие файлы и запускать диагностику.'],
  tools: ['Connection and diagnostics', 'Соединение и диагностика'],
  probeHint: ['Choose a trusted device online above to check its identity without sending a file.', 'Выберите выше доверенное устройство в сети, чтобы проверить его ключ без отправки файла.'],
  tryQuic: ['Try QUIC first, then TCP if needed', 'Попробовать QUIC с переходом на TCP при необходимости'],
  probe: ['Check connection', 'Проверить соединение'],
  summary: ['Show settings and queue totals', 'Показать настройки и размер очереди'],
  nativeOnly: ['Use the desktop app for files, sync, clipboard, sharing, rules and changes to the queue or settings. These actions require local access or change permissions.', 'Для работы с файлами, синхронизацией, буфером обмена и общим доступом, изменения правил, очереди и настроек откройте приложение. Эти действия требуют локального доступа или меняют права.'],
  verified: ['Device identity verified', 'Ключ устройства подтверждён'],
  prehash: ['Hash before sending', 'Хеширование до отправки'],
  compression: ['Compression', 'Сжатие'],
  eco: ['Low power mode', 'Энергосбережение'],
  on: ['On', 'Вкл.'],
  off: ['Off', 'Выкл.'],
  queueJobs: ['Queued jobs', 'Задания в очереди'],
  queueGroups: ['Groups', 'Группы'],
  unknownQueue: ['Queue totals unavailable', 'Сведения об очереди недоступны'],
  drive: ['Browse shared files in Drive', 'Просмотр общих файлов в Drive'],
  driveHint: ['Choose an online trusted device above. Text previews show the first 64 KiB of UTF-8 files.', 'Выберите выше доверенное устройство в сети. Для текста в UTF-8 доступны первые 64 КиБ.'],
  list: ['Load file list', 'Загрузить список файлов'],
  search: ['Search by name or path', 'Поиск по имени или пути'],
  preview: ['Preview text', 'Показать текст'],
  thumbnail: ['Show thumbnail', 'Показать миниатюру'],
  confirmThumbnail: ['Load this image to create a thumbnail? PNG or JPEG up to 16 MiB and 16 MP.', 'Загрузить изображение для миниатюры? PNG или JPEG до 16 МиБ и 16 Мп.'],
  loading: ['Loading…', 'Загрузка…'],
  unavailable: ['Unable to load. Check sharing and the file format.', 'Не удалось загрузить. Проверьте доступ и формат файла.'],
  noFiles: ['No matching files', 'Ничего не найдено'],
  placeholder: ['Type or paste text', 'Напишите или вставьте текст'],
  missing: ['Open the full address provided by TailShare.', 'Откройте полный адрес из TailShare.'],
  expired: ['Session unavailable. Open a new link from TailShare.', 'Сеанс недоступен. Откройте новый адрес из TailShare.'],
  invalid: ['Check the recipient, message type and size.', 'Проверьте получателя, тип и размер сообщения.'],
  network: ['Connection lost', 'Связь прервана'],
  hidden: ['Content hidden', 'Содержимое скрыто'],
  sharing: ['Share over Tailscale', 'Обмен через Tailscale'],
  starting: ['Getting ready…', 'Подготовка…'],
  host: ['Connect in the TailShare app', 'Подключитесь в приложении TailShare'],
  tailscale: ['Connect to Tailscale', 'Подключитесь к Tailscale'],
  refresh: ['Refresh devices', 'Обновить устройства'],
  connect: ['Connect', 'Подключиться'],
  select: ['Choose a recipient', 'Выберите получателя'],
  offline: ['offline', 'офлайн'],
  noOffers: ['No incoming requests', 'Нет запросов на приём'],
  appOnly: ['Available in the app only', 'Доступно только в приложении'],
  bytes: ['B', 'Б'],
  accept: ['Accept', 'Принять'],
  reject: ['Decline', 'Отклонить'],
  noMessages: ['Received messages will appear here', 'Принятые сообщения появятся здесь'],
  confirm: ['Send this message to ', 'Отправить сообщение устройству '],
  connected: ['Connected', 'Подключено'],
  disconnected: ['Disconnected', 'Отключено'],
  unsupported: ['The web interface requires Tailscale.', 'Веб-интерфейс доступен только в Tailscale.'],
  failed: ['Check your connection and verify that the device is trusted.', 'Проверьте подключение и доверие к устройству.'],
  sent: ['Request sent', 'Запрос отправлен'],
  delivered: ['Delivered', 'Доставлено'],
  sending: ['Sending…', 'Отправка…']
};
let drive = null, diagnostic = null, connected = false;
let language, notice = 'starting';
const tr = key => messages[key][language === 'ru' ? 1 : 0];
function localize() {
  const choice = el('language').value;
  language = choice === 'auto' ? (/^ru(-|$)/i.test(navigator.language) ? 'ru' : 'en') : choice;
  document.documentElement.lang = language;
  for (const item of document.querySelectorAll('[data-i18n]')) item.textContent = tr(item.dataset.i18n);
  el('value').placeholder = tr('placeholder');
  if (last) render(JSON.parse(last));
  else {
    el('node').textContent = tr('sharing');
    el('status').textContent = tr(notice);
    el('connect').textContent = tr('connect');
  }
}
try {
  const saved = localStorage.getItem('tailshare.language');
  if (saved === 'en' || saved === 'ru') el('language').value = saved;
} catch { /* Storage is optional. Never persist data from the session. */ }
el('language').onchange = () => {
  try { localStorage.setItem('tailshare.language', el('language').value); } catch {}
  localize();
};
window.addEventListener('languagechange', localize);
localize();

function text(parent, tag, value) {
  const item = document.createElement(tag);
  item.textContent = value;
  parent.append(item);
  return item;
}
async function request(data) {
  if (!token) throw new Error('missing');
  const response = await fetch('/api', {
    method:'POST', signal: AbortSignal.timeout(8000), credentials:'omit', mode:'same-origin', redirect:'error',
    headers:{Authorization:'Bearer '+token,'Content-Type':'application/json'},
    body:JSON.stringify(data)
  });
  if (!response.ok) throw new Error(response.status === 403 ? 'expired' : 'invalid');
  if (data.Cmd === 'state' || data.Cmd.startsWith('drive-') || data.Cmd.startsWith('web-')) return response.json();
}
function render(s) {
  el('node').textContent = s.Self || tr('sharing');
  el('status').textContent = tr(s.Status || (s.Hosted ? 'host' : 'tailscale'));
  el('connect').disabled = s.Hosted && !s.Self;
  el('connect').textContent = s.Self ? tr('refresh') : tr('connect');
  el('connect').onclick = () => action({Cmd:s.Self ? 'peers' : 'connect'});
  const selected = el('peer').value;
  peers = s.Peers || [];
  el('peer').replaceChildren(new Option(tr('select'),''));
  for (const p of peers) {
    el('peer').add(new Option(p.Name+' · '+p.ID+(p.Online?'':' · '+tr('offline')),p.ID));
  }
  el('peer').value = selected;
  el('empty').hidden = peers.length > 0;
  connected = !!s.Self;
  el('quic').disabled = !s.QUICAvailable;
  if (!s.QUICAvailable) el('quic').checked = false;
  const p = selectedPeer();
  if (!connected || (diagnostic && (diagnostic.self !== s.Self ||
      (diagnostic.ID && (p?.ID !== diagnostic.ID || p?.FP !== diagnostic.FP))))) diagnostic = null;
  drawDiagnostics();
  if (drive && !samePeer()) clearDrive();
  update();
  drawDrive();
  const panel = el('offers');
  panel.replaceChildren();
  if (!s.Offers?.length) text(panel,'p',tr('noOffers'));
  for (const offer of s.Offers || []) {
    const row = text(panel,'article','');
    text(row,'strong',offer.Peer);
    const kind = offer.Kind === 'text' ? tr('text') : offer.Kind === 'link' ? tr('link') : '';
    text(row,'p',(kind || tr('appOnly'))+' · '+offer.Total+' '+tr('bytes'));
    const buttons = text(row,'div','');
    buttons.className = 'buttons';
    if (kind) text(buttons,'button',tr('accept')).onclick = () => action({Cmd:'accept',ID:offer.ID});
    const reject = text(buttons,'button',tr('reject'));
    reject.className = 'secondary';
    reject.onclick = () => action({Cmd:'reject',ID:offer.ID});
  }
  const received = el('received');
  received.replaceChildren();
  if (!s.Received?.length) text(received,'p',tr('noMessages'));
  for (const message of s.Received || []) {
    const row = text(received,'article','');
    text(row,'strong',message.Peer);
    text(row,'pre',message.Value);
  }
}
function selectedPeer() {
  return peers.find(p=>p.Online && p.Trusted && p.ID===el('peer').value);
}
function samePeer() {
  const p = selectedPeer();
  return p && p.ID===drive.ID && p.FP===drive.FP;
}
function clearDrive() {
  drive = null;
  el('filter').value = '';
  drawDrive();
}
// Decode a bounded PNG in memory without enabling image URLs in the CSP.
async function drawThumbnail(parent, target) {
  try {
    const bytes = Uint8Array.from(atob(target.thumbnail), c => c.charCodeAt(0));
    const image = await createImageBitmap(new Blob([bytes], {type:'image/png'}));
    try {
      if (target !== drive || !parent.isConnected) return;
      const canvas = document.createElement('canvas');
      canvas.width = image.width;
      canvas.height = image.height;
      canvas.setAttribute('role','img');
      canvas.setAttribute('aria-label',target.name);
      canvas.getContext('2d').drawImage(image,0,0);
      parent.append(canvas);
    } finally { image.close(); }
  } catch {
    if (target === drive && parent.isConnected) text(parent,'p',tr('unavailable'));
  }
}
function drawDrive() {
  el('browser').hidden = !el('drive').checked;
  el('catalog').hidden = !drive?.items;
  el('driveStatus').textContent = drive?.pending ? tr('loading') : drive?.error ? tr('unavailable') : '';
  const preview = el('preview');
  preview.replaceChildren();
  if (drive?.thumbnail) {
    text(preview,'strong',drive.name);
    drawThumbnail(text(preview,'div',''),drive);
  } else if (drive?.value !== undefined) {
    text(preview,'strong',drive.name);
    text(preview,'pre',drive.value);
  }
  drawFiles();
}
function drawFiles() {
  const files = el('files');
  files.replaceChildren();
  if (!drive?.items) return;
  const query = el('filter').value.trim().toLowerCase();
  for (const item of drive.items) {
    if (!item.name.toLowerCase().includes(query)) continue;
    const row = text(files,'article','');
    text(row,'bdi',item.name+(item.dir?'/':''));
    if (!item.dir) {
      text(row,'span',item.size+' '+tr('bytes'));
      const image = /\.(png|jpe?g)$/i.test(item.name);
      if (image && !(item.size > 0 && item.size <= 16*1024*1024)) continue;
      const button = text(row,'button',tr(image?'thumbnail':'preview'));
      button.className = 'secondary';
      button.disabled = drive.pending;
      button.onclick = () => loadDrive(item,image);
    }
  }
  if (!files.childElementCount) text(files,'p',tr('noFiles'));
}
function loadDrive(item,image) {
  const p = selectedPeer();
  if (!el('drive').checked || !p || drive?.pending || busy || document.hidden) return;
  if (item && (!drive || !samePeer())) return;
  if (image && !confirm(tr('confirmThumbnail')+'\n\n'+p.ID+'\n'+item.name+' · '+item.size+' '+tr('bytes'))) return;
  const cmd = image ? 'drive-thumbnail' : item ? 'drive-preview' : 'drive-list';
  const data = {Cmd:cmd,ID:p.ID,FP:p.FP,Confirm:true};
  if (item) {
    data.Value = item.id;
    data.Request = drive.request;
  } else clearDrive();
  drive = {ID:p.ID,FP:p.FP,pending:true,items:drive?.items,name:item?.name};
  drawDrive();
  action(data, drive);
}
function drawDiagnostics() {
  el('diagnostics').hidden = !el('tools').checked;
  const result = el('result');
  result.replaceChildren();
  if (!diagnostic) return;
  if (diagnostic.pending) return text(result,'p',tr('loading'));
  const d = diagnostic.result;
  if (!d?.OK) return text(result,'p',tr('failed'));
  if (diagnostic.ID) return text(result,'p',tr('verified')+' · '+diagnostic.ID);
  const s = d.Summary;
  const table = text(result,'dl','');
  function row(name, value) {
    text(table,'dt',name);
    text(table,'dd',value);
  }
  for (const key of ['QUIC','Prehash','Compression','Eco']) {
    row(key==='QUIC' ? key : tr(key.toLowerCase()),tr(s[key]?'on':'off'));
  }
  if (s.QueueKnown) {
    row(tr('queueJobs'),s.Jobs);
    row(tr('queueGroups'),s.Groups);
  } else text(result,'p',tr('unknownQueue'));
}
function diagnose(probe) {
  if (busy || document.hidden || !connected || !el('tools').checked || diagnostic?.pending) return;
  const data = {Cmd:probe?'web-probe':'web-status',Confirm:true};
  if (probe) {
    const p = selectedPeer();
    if (!p || !confirm(tr('probe')+'?\n'+p.ID+' · '+p.Name+'\nSHA-256 '+p.FP)) return;
    data.ID = p.ID;
    data.FP = p.FP;
    data.Value = el('quic').checked ? 'quic' : 'tcp';
  }
  diagnostic = {pending:true,self:el('node').textContent,ID:data.ID,FP:data.FP};
  drawDiagnostics();
  action(data,diagnostic);
}
function update() {
  el('summary').disabled = busy || !connected || !!diagnostic?.pending;
  el('probe').disabled = el('summary').disabled || !selectedPeer();
  el('list').disabled = busy || !selectedPeer() || !!drive?.pending;
  el('send').disabled = busy || !el('peer').value || !el('value').value;
}
function redact(message) {
  ++epoch;
  clearTimeout(timer);
  busy=false;
  last='';
  peers=[];
  connected=false;
  diagnostic=null;
  el('tools').checked=el('quic').checked=false;
  drawDiagnostics();
  el('drive').checked=false;
  clearDrive();
  for (const id of ['peer','offers','received']) el(id).replaceChildren();
  el('node').textContent=tr('sharing');
  notice = ['missing','expired','invalid','hidden','network'].includes(message) ? message : 'network';
  el('status').textContent=tr(notice);
  el('connect').textContent=tr('connect');
  el('send').disabled=el('connect').disabled=true;
  el('connect').onclick=null;
}
function schedule() {
  clearTimeout(timer);
  if (token && !document.hidden) timer=setTimeout(refresh,2000);
}
async function action(data, target) {
  if (busy || document.hidden) return;
  const mine=++epoch;
  clearTimeout(timer);
  busy = true;
  update();
  try {
    const result = await request(data);
    if (mine!==epoch || document.hidden) return;
    if (target) target.request = result;
    else if (data.Confirm && el('value').value === data.Value) el('value').value = '';
    last='';
  } catch (e) {
    if (mine!==epoch) return;
    redact(e.message);
    schedule();
    return;
  }
  busy=false;
  refresh();
}
el('value').oninput = update;
el('filter').oninput = drawFiles;
el('list').onclick = () => loadDrive();
el('drive').onchange = () => {clearDrive();update();};
el('tools').onchange = () => {diagnostic=null;drawDiagnostics();update();};
el('probe').onclick = () => diagnose(true);
el('summary').onclick = () => diagnose(false);
el('peer').onchange = () => {diagnostic=null;drawDiagnostics();clearDrive();update();};
el('send').onclick = () => {
  const peer = peers.find(p=>p.ID===el('peer').value);
  if (!peer || busy) return;
  const value = el('value').value;
  if (confirm(tr('confirm')+peer.ID+'?\n\n'+peer.Name+'\nSHA-256 '+peer.FP)) {
    action({Cmd:el('kind').value,ID:peer.ID,FP:peer.FP,Value:value,Confirm:true});
  }
};
async function refresh() {
  if (busy || document.hidden) return;
  const mine=++epoch;
  try {
    const target = drive?.pending ? drive : null;
    const check = diagnostic?.pending ? diagnostic : null;
    const poll = target ? {Cmd:'state',Request:target.request,ID:target.ID,FP:target.FP} : {Cmd:'state'};
    if (check) poll.Diagnostic = check.request;
    const state=await request(poll);
    if (mine!==epoch || document.hidden) return;
    if (target && drive===target && state.Drive?.Action) {
      drive.pending=false;
      drive.error=state.Drive.Action==='error';
      if (state.Drive.Action==='list') drive.items=state.Drive.Items || [];
      if (state.Drive.Action==='thumbnail') drive.thumbnail=state.Drive.Value;
      if (state.Drive.Action==='preview') drive.value=state.Drive.Value || '';
      last='';
    }
    if (check && diagnostic===check && state.Diagnostic?.Done) {
      diagnostic.pending=false;
      diagnostic.result=state.Diagnostic;
      last='';
    }
    delete state.Diagnostic;
    delete state.Drive;
    const next=JSON.stringify(state);
    if (next!==last) {last=next;render(state);}
  } catch (e) {
    if (mine!==epoch) return;
    redact(e.message);
  }
  schedule();
}
function pause() {redact('hidden');}
document.addEventListener('visibilitychange',()=>document.hidden ? pause() : refresh());
window.addEventListener('pagehide',pause);
window.addEventListener('pageshow',refresh);
window.addEventListener('offline',()=>{redact('network');schedule();});
window.addEventListener('online',refresh);
refresh();
