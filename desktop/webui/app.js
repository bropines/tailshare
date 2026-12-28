'use strict';
const token = location.hash.slice(1);
history.replaceState(null, '', '/');
const el = id => document.getElementById(id);
let peers = [], last = '', busy = false, epoch = 0, timer;
function text(parent, tag, value) {
  const item = document.createElement(tag);
  item.textContent = value;
  parent.append(item);
  return item;
}
async function request(data) {
  if (!token) throw new Error('Откройте полный адрес из TailShare.');
  const response = await fetch('/api', {
    method:'POST', signal: AbortSignal.timeout(8000), credentials:'omit', mode:'same-origin', redirect:'error',
    headers:{Authorization:'Bearer '+token,'Content-Type':'application/json'},
    body:JSON.stringify(data)
  });
  if (!response.ok) throw new Error(response.status === 403 ?
    'Сеанс недоступен. Откройте новый адрес из TailShare.' :
    'Действие недоступно. Проверьте получателя, тип и размер сообщения.');
  if (data.Cmd === 'state') return response.json();
}
function render(s) {
  el('node').textContent = s.Self || 'Обмен через Tailscale';
  el('status').textContent = s.Status || (s.Hosted ? 'Подключитесь в приложении TailShare' : 'Подключитесь к Tailscale');
  el('connect').disabled = s.Hosted && !s.Self;
  el('connect').textContent = s.Self ? 'Обновить устройства' : 'Подключиться';
  el('connect').onclick = () => action({Cmd:s.Self ? 'peers' : 'connect'});
  const selected = el('peer').value;
  peers = s.Peers || [];
  el('peer').replaceChildren(new Option('Выберите получателя',''));
  for (const p of peers) {
    el('peer').add(new Option(p.Name+' · '+p.ID+(p.Online?'':' · офлайн'),p.ID));
  }
  el('peer').value = selected;
  el('empty').hidden = peers.length > 0;
  update();
  const panel = el('offers');
  panel.replaceChildren();
  if (!s.Offers?.length) text(panel,'p','Нет запросов на приём');
  for (const offer of s.Offers || []) {
    const row = text(panel,'article','');
    text(row,'strong',offer.Peer);
    const kind = offer.Kind === 'text' ? 'Текст' : offer.Kind === 'link' ? 'Ссылка' : '';
    text(row,'p',(kind || 'Доступно только в приложении')+' · '+offer.Total+' Б');
    const buttons = text(row,'div','');
    buttons.className = 'buttons';
    if (kind) text(buttons,'button','Принять').onclick = () => action({Cmd:'accept',ID:offer.ID});
    const reject = text(buttons,'button','Отклонить');
    reject.className = 'secondary';
    reject.onclick = () => action({Cmd:'reject',ID:offer.ID});
  }
  const received = el('received');
  received.replaceChildren();
  if (!s.Received?.length) text(received,'p','Принятые сообщения появятся здесь');
  for (const message of s.Received || []) {
    const row = text(received,'article','');
    text(row,'strong',message.Peer);
    text(row,'pre',message.Value);
  }
}
function update() {
  el('send').disabled = busy || !el('peer').value || !el('value').value;
}
function redact(message) {
  ++epoch;
  clearTimeout(timer);
  busy=false;
  last='';
  peers=[];
  for (const id of ['peer','offers','received']) el(id).replaceChildren();
  el('node').textContent='Обмен через Tailscale';
  el('status').textContent=message;
  el('send').disabled=el('connect').disabled=true;
  el('connect').onclick=null;
}
function schedule() {
  clearTimeout(timer);
  if (token && !document.hidden) timer=setTimeout(refresh,2000);
}
async function action(data) {
  if (busy || document.hidden) return;
  const mine=++epoch;
  clearTimeout(timer);
  busy = true;
  update();
  try {
    await request(data);
    if (mine!==epoch || document.hidden) return;
    if (data.Confirm && el('value').value === data.Value) el('value').value = '';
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
el('value').oninput = el('peer').onchange = update;
el('send').onclick = () => {
  const peer = peers.find(p=>p.ID===el('peer').value);
  if (!peer || busy) return;
  const value = el('value').value;
  if (confirm('Отправить сообщение устройству '+peer.ID+'?\n\n'+peer.Name+'\nSHA-256 '+peer.FP)) {
    action({Cmd:el('kind').value,ID:peer.ID,FP:peer.FP,Value:value,Confirm:true});
  }
};
async function refresh() {
  if (busy || document.hidden) return;
  const mine=++epoch;
  try {
    const state=await request({Cmd:'state'});
    if (mine!==epoch || document.hidden) return;
    const next=JSON.stringify(state);
    if (next!==last) {last=next;render(state);}
  } catch (e) {
    if (mine!==epoch) return;
    redact(e.message);
  }
  schedule();
}
function pause() {redact('Содержимое скрыто');}
document.addEventListener('visibilitychange',()=>document.hidden ? pause() : refresh());
window.addEventListener('pagehide',pause);
window.addEventListener('pageshow',refresh);
window.addEventListener('offline',()=>{redact('Связь прервана');schedule();});
window.addEventListener('online',refresh);
refresh();
