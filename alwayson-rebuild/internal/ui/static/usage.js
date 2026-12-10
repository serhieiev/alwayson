const measures = [
  ['rpm', 'Requests this minute', row => row.minute.requests],
  ['tpm', 'Tokens this minute', row => row.minute.tokens],
  ['rpd', 'Requests today', row => row.day.requests],
  ['vpd', 'Voice minutes today', row => row.day.voice_seconds / 60],
  ['cpd', 'Estimated USD today', row => row.day.estimated_usd],
];

function renderUsage(data) {
  const panel = document.getElementById('usage-models');
  const fragment = document.createDocumentFragment();
  for (const row of data.models) {
    const card = document.createElement('section');
    const heading = document.createElement('h3');
    heading.textContent = row.model;
    card.append(heading);
    for (const [key, title, value] of measures) {
      const used = value(row), limit = row.limits[key];
      const label = document.createElement('label');
      const count = document.createElement('span');
      count.textContent = used.toLocaleString(undefined, {maximumFractionDigits: key === 'cpd' ? 6 : 2}) +
        ' / ' + (limit || 'unlimited');
      label.append(title, count);
      if (limit) {
        const bar = document.createElement('progress');
        bar.max = limit;
        bar.value = used;
        bar.setAttribute('aria-label', title + ' for ' + row.model);
        label.append(bar);
      }
      card.append(label);
    }
    const blocked = document.createElement('p');
    blocked.textContent = 'Blocked today: ' + row.day.blocked + (row.last_cap ? ' · ' + row.last_cap : '');
    card.append(blocked);
    fragment.append(card);
  }
  panel.replaceChildren(fragment);
  document.getElementById('usage-status').textContent =
    data.storage + ' · Daily reset ' + new Date(data.day_reset).toLocaleString();
}

export function mountUsage() {
  const refresh = document.getElementById('usage-refresh');
  let timer, loading = false;
  async function load() {
    if (loading) return;
    loading = true;
    try {
      const res = await fetch('/api/usage');
      if (!res.ok) throw new Error('Usage request failed (' + res.status + ')');
      renderUsage(await res.json());
    } catch (e) {
      document.getElementById('usage-status').textContent = e.message;
    } finally { loading = false; }
  }
  refresh.onclick = load;
  return function setUsageActive(active) {
    clearInterval(timer);
    if (active) { load(); timer = setInterval(load, 5000); }
  };
}
