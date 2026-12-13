const $ = id => document.getElementById(id);
function el(tag, cls, text) { const e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; }
function ago(t) {
  if (!t) return '—';
  const s = Math.max(0, Math.round((Date.now() - new Date(t)) / 1000));
  return s < 60 ? s + ' с назад' : s < 3600 ? Math.floor(s / 60) + ' мин назад' : new Date(t).toLocaleString();
}
function hhmm(t) { return t ? new Date(t).toLocaleTimeString([], {hour: '2-digit', minute: '2-digit'}) : '—'; }
// «2 ч 5 мин», «3 мин», «40 с» — длительность с момента t.
function dur(t) {
  const s = Math.max(0, Math.round((Date.now() - new Date(t)) / 1000));
  const d = Math.floor(s / 86400), h = Math.floor(s % 86400 / 3600), m = Math.floor(s % 3600 / 60);
  return d ? d + ' д ' + h + ' ч' : h ? h + ' ч ' + m + ' мин' : m ? m + ' мин' : s + ' с';
}
// время, а если не сегодня — и дата
function when(t) {
  if (!t) return '—';
  const d = new Date(t);
  return d.toDateString() === new Date().toDateString() ? hhmm(t) : d.toLocaleString([], {day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit'});
}
const handlerName = {rules: 'правило', music: 'музыка', radioctl: 'плеер', llm: 'LLM', audiosay: 'голос из файла', '': 'бэкенд'};

function flash(id, ok, text) {
  const e = $(id);
  clearTimeout(e.flashTimer);
  e.classList.toggle('ok', ok);
  e.classList.toggle('err', !ok);
  e.textContent = text;
  if (ok) e.flashTimer = setTimeout(() => { e.textContent = ''; }, 3000);
}

async function requestJSON(url, options) {
  let response;
  try {
    response = await fetch(url, options);
  } catch (err) {
    throw new Error('Нет связи с прокси');
  }
  const data = await response.json().catch(() => null);
  if (!response.ok || data === null) {
    const message = response.ok ? 'Некорректный ответ прокси' : 'Ошибка HTTP ' + response.status;
    throw Object.assign(new Error(data?.error || message), {status: response.status, data});
  }
  return data;
}

function postJSON(url, data) {
  const options = {method: 'POST'};
  if (data !== undefined) {
    options.headers = {'Content-Type': 'application/json'};
    options.body = JSON.stringify(data);
  }
  return requestJSON(url, options);
}

// Пока запрос выполняется, сохраняем только последнее изменение.
function queueWrite(write) {
  let timer, pending, running = false, revision = 0;
  async function drain() {
    if (running || !pending) return;
    const {value, version} = pending;
    pending = null;
    running = true;
    try {
      await write(value, () => version === revision);
    } finally {
      running = false;
      drain();
    }
  }
  return (value, delay = 0) => {
    const version = ++revision;
    clearTimeout(timer);
    pending = null;
    timer = setTimeout(() => {
      pending = {value, version};
      drain();
    }, delay);
  };
}
// Сводка /status: строка сверху (здоровье) и блок внизу (конфиг).
function renderStatus(j) {
  const lapiTxt = {on: 'включён', pending: 'включается…', disabled: 'выключен', error: 'ошибка'};
  const lapiDot = {on: 'ok', pending: 'warn', disabled: '', error: 'bad'};
  const up = j.upstream || {}, last = up.last || {}, res = up.resolve || {};
  const upBad = last.error || res.error;
  // ошибки пишем прямо в строке, а не только в подсказке
  const items = [
    ['ok', 'Прокси работает ' + dur(j.started_at), 'запущен ' + new Date(j.started_at).toLocaleString()],
    [lapiDot[j.lapi.state], 'lapi ' + (lapiTxt[j.lapi.state] || j.lapi.state) + (j.lapi.error ? ': ' + j.lapi.error : ''), j.lapi.error || ''],
    [upBad ? 'bad' : last.ok_at ? 'ok' : 'warn',
      'Бэкенд ' + (upBad ? 'ошибка: ' + upBad + (last.ok_at ? ', последний успех ' + ago(last.ok_at) : '') : last.ok_at ? 'на связи' : 'ещё не звонили'),
      last.ok_at ? 'последний дозвон ' + ago(last.ok_at) + (last.ip ? ' (' + last.ip + ')' : '') : ''],
  ];
  if (j.config.last_reload_error || j.config.restart_required.length) items.push(['warn', 'конфиг: см. внизу', '']);
  const bar = $('bar'); bar.replaceChildren();
  for (const [dot, text, title] of items) {
    const it = el('span', 'it'); it.title = title;
    it.append(el('span', 'dot ' + dot), el('span', '', text)); bar.append(it);
  }
  renderPlayer(j);
  renderLog(j.recent || []);

  const ph = j.phrases, m = ph.music;
  const q = a => a.map(x => '«' + x + '»').join(', ');
  const rows = m.enabled ? [
    ['Музыка', m.mts ? 'МТС Музыка' : 'только свои треки (нет токена МТС)'],
    ['Триггеры', q(m.prefixes) + ' + название'],
    ['Свои треки', m.tracks ? m.tracks + ' в settings.yaml' : 'нет'],
  ] : [['Музыка', 'выключена']];
  rows.push(
    ['LLM', ph.llm ? (ph.llm_model || 'включена') + ', по словам ' + q(ph.llm_prefixes || []) : 'выключена'],
    ['Правила', ph.rules ? ph.rules + ' шт., список ниже' : 'нет'],
  );
  if (ph.debug) rows.push(['Debug', 'включён: фразы пишутся в лог целиком']);
  rows.push(
    ['Бэкенд в DNS', (res.ips ? res.ips.join(', ') : '—') + ' (через ' + (res.dns || '—') + ', ' + ago(res.ok_at) + ')'],
    ['Файл', j.config.path],
    ['Загружен', when(j.config.loaded_at) + (j.config.reloads ? ', перечитан раз: ' + j.config.reloads : '')],
  );
  const dl = $('diag'); dl.replaceChildren();
  for (const [k, v] of rows) dl.append(el('dt', '', k), el('dd', '', v));
  const rl = $('rules'); rl.replaceChildren();
  for (const r of ph.rules_list || []) { const tr = el('tr'); tr.append(el('td', '', '«' + r.match + '»'), el('td', '', '→ ' + r.action)); rl.append(tr); }
  $('rulesBox').hidden = !(ph.rules_list || []).length;
  const w = $('cfgWarn'); w.replaceChildren();
  if (j.config.last_reload_error) w.append(el('div', 'warnbox err', 'Последний reload не применён: ' + j.config.last_reload_error));
  if (j.config.restart_required.length) w.append(el('div', 'warnbox', 'Изменено в файле, но применится только после рестарта: ' + j.config.restart_required.join(', ')));
  $('status').textContent = JSON.stringify(j, null, 2);
}
let likePending = false, canLike = false;
function renderPlayer(j) {
  const m = j.phrases.music, r = j.radio || {};
  $('npBox').hidden = !m.enabled;
  const on = !!(r.session && r.active && r.playing);
  if (r.session) {
    $('npTrack').textContent = r.playing || r.title || r.name || 'поток';
    $('npSub').textContent = [r.name, on ? 'играет' : 'на паузе или остановлен', r.queued ? 'в очереди ' + r.queued : ''].filter(Boolean).join(' · ');
  } else {
    $('npTrack').textContent = 'ничего не играет';
    $('npSub').textContent = 'скажите колонке «' + m.prefixes[0] + ' мою волну»';
  }
  canLike = on && m.mts;
  $('like').disabled = likePending || !canLike;
  $('like').title = !m.mts ? 'нет токена МТС' : on ? 'лайк в МТС Музыке' : 'поток не играет';
  const heard = r.heard || [], ol = $('heard'); ol.replaceChildren();
  for (const t of heard) ol.append(el('li', '', t));
  $('heardBox').hidden = !heard.length;
}
function renderLog(list) {
  const tb = $('log'); tb.replaceChildren();
  if (!list.length) {
    const tr = el('tr'), td = el('td', 'muted', 'Пока ничего не сказали');
    td.colSpan = 3; tr.append(td); tb.append(tr);
    return;
  }
  for (const e of list.slice(0, 15)) {
    const tr = el('tr'), tag = el('span', 'tag ' + e.handler, handlerName[e.handler] || e.handler);
    tag.title = e.handler ? 'ответ подменил прокси' : 'прокси не трогал, ответил штатный бэкенд';
    const td = el('td'); td.append(tag);
    tr.append(el('td', '', when(e.at)), el('td', '', e.asr), td); tb.append(tr);
  }
}
$('like').onclick = async () => {
  likePending = true;
  $('like').disabled = true;
  try {
    const j = await postJSON('like');
    flash('npRes', true, '♥ «' + j.title + '» в МТС');
  } catch (err) {
    flash('npRes', false, err.message);
  } finally {
    likePending = false;
    $('like').disabled = !canLike;
    status();
  }
};
let statusPending = false;
async function status() {
  if (statusPending) return;
  statusPending = true;
  try {
    renderStatus(await requestJSON('status'));
  } catch (err) {
    const it = el('span', 'it');
    it.append(el('span', 'dot bad'), el('span', '', err.status ? err.message : 'Нет связи с прокси'));
    $('bar').replaceChildren(it);
  } finally {
    statusPending = false;
  }
}
setInterval(() => { if (document.visibilityState === 'visible') status(); }, 5000);
document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'visible') status(); });
$('reload').onclick = async () => {
  $('reload').disabled = true;
  try {
    await postJSON('reload');
    flash('reloadRes', true, 'Конфиг перечитан');
  } catch (err) {
    flash('reloadRes', false, err.message);
  } finally {
    $('reload').disabled = false;
    status();
  }
};
$('sayForm').onsubmit = async ev => {
  ev.preventDefault();
  const input = $('sayText').value;
  const text = input.trim(), raw = $('rawPhrase').checked;
  if (!text) return;
  $('say').disabled = true;
  try {
    await postJSON('say', {text, raw});
    flash('sayRes', true, 'Отправлено');
    if ($('sayText').value === input) $('sayText').value = '';
    if (raw) setTimeout(status, 1500);
  } catch (err) {
    flash('sayRes', false, err.message);
  } finally {
    $('say').disabled = false;
  }
};

let volumeRemote, volumeEvents = 0, volumePointer = null, volumePending = false;
const volKey = 'capsula.volBeforeMute';
function volStore(v) { try { v == null ? localStorage.removeItem(volKey) : localStorage.setItem(volKey, v); } catch (e) {} }
function volStored() { try { return parseInt(localStorage.getItem(volKey), 10) || null; } catch (e) { return null; } }
function volShow(v, pct) {
  $('vol').value = v;
  $('volDown').disabled = v === 0;
  $('volUp').disabled = v === 100;
  $('volV').textContent = v + ' / 100';
  $('volV').title = pct == null ? '' : pct + '% в PulseAudio';
  // иконки Lucide volume-x / volume-1 / volume-2
  $('volMute').dataset.lvl = v === 0 ? 0 : v < 34 ? 1 : 2;
  const label = v > 0 ? 'Выключить звук' : 'Вернуть звук';
  $('volMute').title = label;
  $('volMute').setAttribute('aria-label', label);
}
function showRemoteVolume() {
  if (volumeRemote && volumePointer === null && !volumePending) {
    volShow(volumeRemote.value, volumeRemote.percent);
  }
}
function acceptVolume(value) {
  volumeRemote = value;
  $('volControls').disabled = $('sayControls').disabled = false;
  showRemoteVolume();
}
async function syncVolume() {
  const events = volumeEvents;
  const value = await requestJSON('volume');
  if (events === volumeEvents) acceptVolume(value);
}
const saveVolume = queueWrite(async (value, isLatest) => {
  let error = '';
  try {
    await postJSON('volume', {value});
  } catch (err) {
    error = err.message;
  }
  if (!isLatest()) return;
  try {
    await syncVolume();
  } catch (err) {
    error ||= err.message;
  }
  if (isLatest()) {
    volumePending = false;
    $('volErr').textContent = error;
    showRemoteVolume();
  }
});
function volSet(v, delay) {
  v = Math.max(0, Math.min(100, v));
  volumePending = true;
  volShow(v);
  saveVolume(v, delay);
}
// Соседние уровни на кривой PulseAudio иногда совпадают.
const volumeStep = 2;
$('volDown').onclick = () => volSet($('vol').valueAsNumber - volumeStep, 150);
$('volUp').onclick = () => volSet($('vol').valueAsNumber + volumeStep, 150);
$('vol').oninput = () => volSet($('vol').valueAsNumber, 150);
$('vol').onpointerdown = e => { volumePointer = e.pointerId; };
function endVolumeDrag(e) {
  if (e.pointerId !== volumePointer) return;
  volumePointer = null;
  showRemoteVolume();
}
window.addEventListener('pointerup', endVolumeDrag);
window.addEventListener('pointercancel', endVolumeDrag);
$('volMute').onclick = () => {
  const v = $('vol').valueAsNumber;
  if (v > 0) { volStore(v); volSet(0); } else { volSet(volStored() || 10); volStore(null); }
};
async function startVolume() {
  try {
    await syncVolume();
  } catch (err) {
    if (err.status === 404) {
      $('volV').textContent = '—';
      $('volErr').textContent = $('sayRes').textContent = 'Управление колонкой выключено в настройках';
      return;
    }
    if (err.status === 502) $('sayControls').disabled = false;
    $('volErr').textContent = err.message;
  }
  const es = new EventSource('volume/stream');
  let streamError = false;
  es.onmessage = e => {
    volumeEvents++;
    if (streamError || !volumeRemote) $('volErr').textContent = '';
    streamError = false;
    acceptVolume(JSON.parse(e.data));
  };
  es.addEventListener('fail', e => {
    streamError = true;
    $('volErr').textContent = e.data;
  });
  es.onerror = () => {
    if (!streamError) $('volErr').textContent = 'Нет связи, переподключаюсь…';
    streamError = true;
  };
}

// LED-кольцо и светомузыка: состояние на сервере, превью — кадры из /rgb/stream.
const SVGNS = 'http://www.w3.org/2000/svg';
const effectNames = {static: 'Узор', gradient: 'Градиент', spin: 'Вращение', breathe: 'Дыхание',
  fade: 'Перелив', wave: 'Волна', comet: 'Комета', rainbow: 'Радуга', off: 'Выкл',
  spectrum: '♫ Спектр', vu: '♫ Уровень', beat: '♫ Бит'};
const musicModeNames = {off: 'Выкл', stream: 'Под нашу музыку', always: 'Всегда'};
const presets = {
  'Красный': ['#ff0000'], 'Тёплый': ['#ff8c20'], 'Белый': ['#ffffff'], 'RGB': ['#ff0000', '#00ff00', '#0000ff'],
  'Закат': ['#ff2a00', '#ff7a00', '#c0007a', '#5a00c8'], 'Океан': ['#00e0ff', '#0050ff', '#00ffa0'],
  'Лес': ['#20ff40', '#a0ff00', '#007a20'], 'Неон': ['#ff00c8', '#00f0ff'],
  'Радуга': ['#ff0000', '#ff8000', '#ffff00', '#00ff00', '#00ffff', '#0000ff', '#8000ff', '#ff00ff'],
};
let ringDraft, ringConfirmed, ringActive, ringPending = false, ringRevision = 0;
let ringPolling = false, ringMissing = false, ringStream;

// Палитра: пипетки с «×», кнопка «+» и пресеты. change(now): now — отправить сразу.
function makePalette(box, presetBox, change) {
  const add = el('button', '', '+');
  add.type = 'button';
  add.setAttribute('aria-label', 'Добавить цвет');
  function labelColors() {
    const colors = box.querySelectorAll('.sw');
    colors.forEach((sw, i) => {
      sw.firstElementChild.setAttribute('aria-label', 'Цвет ' + (i + 1));
      sw.lastElementChild.setAttribute('aria-label', 'Удалить цвет ' + (i + 1));
      sw.lastElementChild.disabled = colors.length < 2;
    });
  }
  const pal = {
    get: () => [...box.querySelectorAll('input[type=color]')].map(i => i.value.slice(1)),
    set: cs => { box.querySelectorAll('.sw').forEach(e => e.remove()); cs.forEach(addColor); labelColors(); },
  };
  function addColor(v) {
    const sw = el('span', 'sw');
    const inp = document.createElement('input'); inp.type = 'color'; inp.value = v; inp.oninput = () => change(false);
    const del = el('button', '', '×');
    del.type = 'button';
    del.onclick = () => { sw.remove(); labelColors(); add.focus(); change(false); };
    sw.append(inp, del); box.insertBefore(sw, add);
    return inp;
  }
  add.onclick = () => {
    const p = pal.get();
    const input = addColor('#' + (p[p.length - 1] || 'ffffff'));
    labelColors();
    input.focus();
    change(false);
  };
  box.append(add);
  for (const [name, cs] of Object.entries(presets)) {
    const b = el('button', '', name); b.type = 'button';
    b.onclick = () => { pal.set(cs); change(true); };
    presetBox.append(b);
  }
  return pal;
}
// Ряд кнопок-переключателей; pick(v) — выбор.
function makeSeg(box, items, names, pick) {
  for (const v of items) {
    const b = el('button', '', names[v] || v); b.type = 'button'; b.dataset.v = v;
    b.onclick = () => pick(v);
    box.append(b);
  }
}
function markSeg(box, v) {
  box.querySelectorAll('button').forEach(b => {
    const selected = b.dataset.v === v;
    b.classList.toggle('on', selected);
    b.setAttribute('aria-pressed', selected);
  });
}

const ringPal = makePalette($('palette'), $('presets'), now => {
  const updates = {colors: ringPal.get()};
  if (now && ringDraft.effect === 'off') updates.effect = 'static';
  changeRing(updates, 'ringErr', now ? 0 : 120);
});
const musicPal = makePalette($('mpalette'), $('mpresets'), now => {
  changeRing({music_colors: musicPal.get()}, 'musicErr', now ? 0 : 120);
});

function changeRing(updates, feedback = 'ringErr', delay = 0) {
  ringDraft = {...ringDraft, ...updates};
  ringRevision++;
  ringPending = true;
  showRingSelection();
  saveRing({state: ringDraft, feedback}, delay);
}
const saveRing = queueWrite(async ({state, feedback}, isLatest) => {
  let error = '';
  try {
    const j = await postJSON('rgb', state);
    ringConfirmed = j.state;
    ringActive = j.active || ringConfirmed.effect;
  } catch (err) {
    if (err.data?.state) {
      ringConfirmed = err.data.state;
      ringActive = ringConfirmed.effect;
    }
    error = err.message;
  }
  if (!isLatest()) return;
  ringPending = false;
  $('ringErr').textContent = $('musicErr').textContent = '';
  if (error) {
    $(feedback).textContent = error;
    fillRingControls(ringConfirmed);
  } else {
    ringDraft = ringConfirmed;
    showRingSelection();
  }
  showActive(ringActive);
});
function showRingSelection() {
  markSeg($('effects'), ringDraft.effect);
  $('rgbOff').setAttribute('aria-pressed', ringDraft.effect === 'off');
  markSeg($('musicOn'), ringDraft.music_on);
  markSeg($('musicFx'), ringDraft.music);
}
function fillRingControls(st) {
  ringDraft = st;
  ringPal.set(st.colors?.length ? st.colors.map(c => '#' + c) : ['#ff0000']);
  $('musicOwn').checked = !!st.music_colors?.length;
  musicPal.set((st.music_colors || []).map(c => '#' + c));
  showMusicPal();
  $('topOwn').checked = !!st.top;
  $('topColor').disabled = !st.top;
  if (st.top) $('topColor').value = '#' + st.top;
  $('delay').value = st.delay_ms; $('delayV').value = st.delay_ms + ' мс';
  $('speed').value = Math.log2(st.speed); $('speedV').value = st.speed + '×';
  $('bright').value = st.brightness; $('brightV').value = st.brightness + '%';
  showRingSelection();
}
function showActive(active) {
  ringActive = active;
  const name = effectNames[active] || active;
  $('ringLabel').textContent = name;
  $('ringNow').textContent = active === ringConfirmed.effect ? '' : 'Светомузыка активна';
  $('ringPreview').setAttribute('aria-label', 'Превью подсветки. Активный эффект: ' + name);
}
function showMusicPal() {
  $('musicPalBox').hidden = !$('musicOwn').checked;
  $('musicPalHint').hidden = $('musicOwn').checked;
}

// Кадр колонки: 12 диодов кольца и верхний последним.
function drawRing(all) {
  const frame = all.length === 13 ? all.slice(0, 12) : all;
  const t = all.length === 13 ? all[12] : '000000';
  $('topLed').setAttribute('fill', t === '000000' ? '#2a2a2a' : '#' + t);
  $('topHalo').setAttribute('fill', t === '000000' ? 'none' : '#' + t);
  const g = $('leds'), h = $('halo'), n = frame.length;
  if (g.childElementCount !== n) {
    g.innerHTML = ''; h.innerHTML = '';
    const r = Math.min(9, 85 * Math.PI / n * 0.7);
    for (let i = 0; i < n; i++) {
      const a = 2 * Math.PI * i / n - Math.PI / 2;
      for (const [parent, rr] of [[h, r * 1.8], [g, r]]) {
        const c = document.createElementNS(SVGNS, 'circle');
        c.setAttribute('cx', (85 * Math.cos(a)).toFixed(2)); c.setAttribute('cy', (85 * Math.sin(a)).toFixed(2));
        c.setAttribute('r', rr.toFixed(2)); parent.append(c);
      }
    }
  }
  for (let i = 0; i < n; i++) {
    const col = '#' + frame[i], dark = frame[i] === '000000';
    g.children[i].setAttribute('fill', dark ? '#2a2a2a' : col);
    h.children[i].setAttribute('fill', dark ? 'none' : col);
  }
}

$('speed').oninput = () => {
  const multiplier = Math.pow(2, $('speed').valueAsNumber);
  const speed = Math.max(0.1, Math.min(10, Math.round(multiplier * 100) / 100));
  $('speedV').value = speed + '×';
  changeRing({speed}, 'ringErr', 120);
};
$('bright').oninput = () => {
  const brightness = $('bright').valueAsNumber;
  $('brightV').value = brightness + '%';
  changeRing({brightness}, 'ringErr', 120);
};
$('topOwn').onchange = () => {
  $('topColor').disabled = !$('topOwn').checked;
  changeRing({top: $('topOwn').checked ? $('topColor').value.slice(1) : ''});
};
$('topColor').oninput = () => changeRing({top: $('topColor').value.slice(1)}, 'ringErr', 120);
$('delay').oninput = () => {
  const delay_ms = $('delay').valueAsNumber;
  $('delayV').value = delay_ms + ' мс';
  changeRing({delay_ms}, 'musicErr', 120);
};
$('musicOwn').onchange = () => {
  if ($('musicOwn').checked && !musicPal.get().length) musicPal.set(ringPal.get().map(c => '#' + c));
  showMusicPal();
  changeRing({music_colors: $('musicOwn').checked ? musicPal.get() : []}, 'musicErr');
};
$('rgbOff').onclick = () => changeRing({effect: 'off'});
function startRing(j) {
  makeSeg($('effects'), j.effects.filter(effect => effect !== 'off'), effectNames, effect => {
    changeRing({effect, colors: ringPal.get()});
  });
  makeSeg($('musicOn'), j.music_modes, musicModeNames, music_on => changeRing({music_on}, 'musicErr'));
  makeSeg($('musicFx'), j.music_effects, effectNames, music => {
    changeRing({music, music_on: ringDraft.music_on === 'off' ? 'always' : ringDraft.music_on}, 'musicErr');
  });
  $('ringControls').disabled = $('musicControls').disabled = false;
  $('ringErr').textContent = '';
  ringStream = new EventSource('rgb/stream');
  ringStream.onmessage = ev => drawRing(ev.data.split(','));
}
async function refreshRing() {
  if (ringPolling || ringPending || ringMissing || document.visibilityState !== 'visible') return;
  const revision = ringRevision;
  ringPolling = true;
  try {
    const j = await requestJSON('rgb');
    if (revision !== ringRevision) return;
    if (!ringConfirmed) startRing(j);
    if (JSON.stringify(j.state) !== JSON.stringify(ringConfirmed)) fillRingControls(j.state);
    ringConfirmed = j.state;
    showActive(j.active || j.state.effect);
  } catch (err) {
    if (revision !== ringRevision) return;
    if (err.status === 404) {
      ringMissing = true;
      ringStream?.close();
      $('ringControls').disabled = $('musicControls').disabled = true;
      $('ringLabel').textContent = 'Недоступно';
      $('ringNow').textContent = '';
      $('ringPreview').setAttribute('aria-label', 'Превью подсветки недоступно');
      $('ringErr').textContent = 'Управление подсветкой выключено в настройках';
    } else if (!ringConfirmed) {
      $('ringErr').textContent = err.message;
    }
  } finally {
    ringPolling = false;
  }
}
function init() {
  drawRing(new Array(13).fill('000000'));
  startVolume();
  refreshRing();
  setInterval(refreshRing, 3000);
  document.addEventListener('visibilitychange', refreshRing);
  status();
}
init();
