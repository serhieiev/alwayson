const byId = id => document.getElementById(id);
const teamOf = service => service.team || 'Unassigned';
const severityOf = service => service.severity || 'no open issue';

function svg(tag, attrs, text) {
  const node = document.createElementNS('http://www.w3.org/2000/svg', tag);
  for (const [name, value] of Object.entries(attrs)) node.setAttribute(name, value);
  if (text !== undefined) node.textContent = text;
  return node;
}

function polar(angle, xRadius, yRadius) {
  return {x: 310 + Math.cos(angle) * xRadius, y: 145 + Math.sin(angle) * yRadius};
}

function label(text) {
  return text.length > 21 ? text.slice(0, 20) + '…' : text;
}

export class ServiceGraph {
  constructor(open) {
    this.open = open;
    this.input = byId('service-filter');
    this.host = byId('graph');
    this.view = 'graph';
    this.selected = '';
    this.nodes = [];
    this.matches = [];
    this.readHash();
    window.addEventListener('hashchange', () => { this.readHash(); this.highlight(); });
    this.input.addEventListener('input', () => this.filterChanged());
    for (const view of ['graph', 'treemap']) {
      byId(view + '-view').onclick = () => { this.view = view; this.draw(); };
    }
    document.addEventListener('keydown', e => {
      if (byId('workspace-page').hidden || e.isComposing || e.ctrlKey || e.metaKey || e.altKey) return;
      if (e.key === '/' && !e.target.closest('input,textarea,[contenteditable=true]')) {
        e.preventDefault();
        this.input.focus();
        this.input.select();
      } else if (e.key === 'Escape' && (e.target === this.input || e.target.closest('.catalog'))) {
        e.preventDefault();
        this.input.value = '';
        this.filterChanged();
        this.input.focus();
      } else if (e.key === 'Enter' && e.target === this.input && this.matches.length) {
        e.preventDefault();
        this.open(this.matches[0].service);
      }
    });
  }

  readHash() {
    this.input.value = new URLSearchParams(location.hash.slice(1)).get('q') || '';
  }

  filterChanged() {
    const url = new URL(location.href);
    const hash = new URLSearchParams(url.hash.slice(1));
    if (this.input.value) hash.set('q', this.input.value);
    else hash.delete('q');
    url.hash = hash.toString();
    history.replaceState(null, '', url);
    this.highlight();
  }

  load(services) {
    this.services = services;
    this.draw();
  }

  error(message) {
    this.services = undefined;
    this.nodes = [];
    this.matches = [];
    this.host.textContent = message;
    byId('graph-count').textContent = '';
    byId('graph-message').textContent = 'Catalog unavailable';
  }

  select(name) {
    this.selected = name;
    this.highlight();
  }

  draw() {
    for (const view of ['graph', 'treemap']) {
      byId(view + '-view').setAttribute('aria-pressed', String(this.view === view));
    }
    if (!this.services) return;
    this.nodes = [];
    this.host.replaceChildren();
    const groups = new Map();
    for (const service of this.services) {
      const team = teamOf(service);
      if (!groups.has(team)) groups.set(team, []);
      groups.get(team).push(service);
    }
    if (!groups.size) this.host.textContent = 'No services in the catalog.';
    else if (this.view === 'graph') this.drawRing(groups);
    else this.drawTreemap(groups);
    this.highlight();
  }

  register(service, node, edge) {
    const description = [service.service, teamOf(service), 'Tier ' + (service.tier ?? 'unknown'), severityOf(service)].join(' · ');
    node.setAttribute('aria-label', description);
    node.setAttribute('class', 'service-node ' + (service.severity || 'neutral'));
    node.addEventListener('click', () => this.open(this.selected === service.service ? '' : service.service));
    const fields = [service.service, service.namespace, service.team, service.domain, service.qn];
    this.nodes.push({service, node, edge, fields: fields.map(v => String(v ?? '').toLowerCase())});
    return description;
  }

  drawRing(groups) {
    const ring = svg('svg', {viewBox:'0 0 620 290', class:'ownership-ring', role:'group', 'aria-label':'Teams and their services'});
    const links = svg('g', {'aria-hidden':true}), hubs = svg('g', {}), leaves = svg('g', {});
    ring.append(svg('ellipse', {cx:310, cy:145, rx:182, ry:100, class:'orbit'}), links, hubs, leaves);
    let index = 0;
    const count = this.services.length;
    const angleAt = i => (i / count) * 2 * Math.PI;
    for (const [team, services] of groups) {
      const mid = angleAt(index + (services.length - 1) / 2);
      const hub = groups.size === 1 ? {x:270, y:145} : polar(mid, 87, 47);
      const badge = svg('g', {class:'team-hub'});
      badge.append(svg('title', {}, team), svg('rect', {x:hub.x-4, y:hub.y-4, width:8, height:8, rx:2}));
      if (groups.size <= 6) badge.append(svg('text', {x:hub.x, y:hub.y+21, 'text-anchor':'middle'}, label(team)));
      hubs.append(badge);
      for (const service of services) {
        const angle = angleAt(index++);
        const point = polar(angle, 182, 100);
        const bend = polar(angle - 0.38, 118, 72);
        const edge = svg('path', {class:'ownership-edge', d:`M ${hub.x} ${hub.y} Q ${bend.x} ${bend.y} ${point.x} ${point.y}`});
        links.append(edge);
        const node = svg('g', {transform:`translate(${point.x} ${point.y})`, tabindex:0, role:'button'});
        const description = this.register(service, node, edge);
        const right = Math.cos(angle) >= 0;
        const name = svg('text', {x:right ? 10 : -10, y:4, 'text-anchor':right ? 'start' : 'end'}, label(service.service));
        if (count > 16) name.classList.add('dense-label');
        node.append(svg('title', {}, description), svg('circle', {r:10, class:'target'}), svg('circle', {r:4.5, class:'dot'}), name);
        node.onkeydown = e => {
          if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); node.dispatchEvent(new Event('click')); }
        };
        leaves.append(node);
      }
    }
    this.host.append(ring);
  }

  drawTreemap(groups) {
    const map = document.createElement('div');
    map.className = 'treemap';
    for (const [team, services] of groups) {
      const group = document.createElement('div');
      group.className = 'tree-group';
      group.style.flexGrow = services.length;
      const title = document.createElement('strong');
      title.textContent = team;
      const cells = document.createElement('div');
      cells.className = 'tree-cells';
      for (const service of services) {
        const tile = document.createElement('button');
        tile.title = this.register(service, tile);
        tile.textContent = service.service;
        cells.append(tile);
      }
      group.append(title, cells);
      map.append(group);
    }
    this.host.append(map);
  }

  highlight() {
    if (!this.services) return;
    const query = this.input.value.trim().toLowerCase();
    this.matches = [];
    for (const {service, node, edge, fields} of this.nodes) {
      const match = fields.some(field => field.includes(query));
      if (match) this.matches.push(service);
      node.classList.toggle('dimmed', !match);
      node.classList.toggle('matched', !!query && match);
      node.setAttribute('aria-pressed', String(service.service === this.selected));
      edge?.classList.toggle('dimmed', !match);
    }
    byId('graph-count').textContent = `(${this.matches.length}/${this.services.length})`;
    byId('graph-message').textContent = query && !this.matches.length ? 'No matching services' : '';
  }
}
