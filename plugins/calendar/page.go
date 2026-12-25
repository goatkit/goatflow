package main

func handlePageCalendar(args map[string]any) string {
	return jsonString(map[string]any{
		"title":       "Calendar",
		"active_page": "calendar",
		"html":        calendarPageHTML,
	})
}

const calendarPageHTML = `
<div id="gkCalendarApp" class="container mx-auto px-4 py-6 min-h-screen">
  <header class="mb-6 flex flex-wrap items-center justify-between gap-4">
    <div>
      <h1 class="text-3xl font-bold gk-heading"><span class="gk-text-gradient">Calendar &amp; Appointments</span></h1>
      <p class="mt-1 text-sm" style="color: var(--gk-text-muted);">Schedule ticket appointments, recurring events, reminders, team calendars, escalation sync, and iCal feeds.</p>
    </div>
    <div class="flex flex-wrap items-center gap-2">
      <button type="button" id="btnNewCalendar" class="gk-btn-secondary">+ New Calendar</button>
      <button type="button" id="btnNewAppt" class="gk-btn-neon">+ New Appointment</button>
    </div>
  </header>

  <div class="grid grid-cols-1 lg:grid-cols-12 gap-6">
    <!-- Sidebar: Calendars & Actions -->
    <aside class="lg:col-span-3 space-y-4">
      <div class="gk-card-glow rounded-lg p-4">
        <div class="flex items-center justify-between mb-3">
          <h2 class="text-sm font-semibold uppercase tracking-wider" style="color: var(--gk-text-secondary);">Calendars</h2>
          <button type="button" id="btnRefreshCal" class="text-xs gk-link-neon">Refresh</button>
        </div>
        <div id="calendarList" class="space-y-2 text-sm">
          <p style="color: var(--gk-text-muted);">Loading calendars...</p>
        </div>
      </div>

      <div id="selectedCalCard" class="hidden gk-card-glow rounded-lg p-4 space-y-3 text-sm">
        <h3 id="selCalTitle" class="font-semibold" style="color: var(--gk-text-primary);"></h3>
        <div class="flex flex-wrap gap-2">
          <a id="selCalExport" href="#" class="gk-btn-secondary text-xs py-1 px-2">Export .ics</a>
          <button type="button" id="selCalShare" class="gk-btn-secondary text-xs py-1 px-2">Share &amp; Rules</button>
          <button type="button" id="selCalSync" class="gk-btn-secondary text-xs py-1 px-2">Sync Escalations</button>
        </div>
        <div>
          <label class="block text-xs mb-1" style="color: var(--gk-text-muted);">iCal Subscription URL</label>
          <div class="flex gap-1">
            <input id="selCalSubURL" type="text" readonly class="gk-input-neon w-full text-xs py-1 px-2" />
            <button type="button" id="selCalCopySub" class="gk-btn-secondary text-xs py-1 px-2">Copy</button>
          </div>
          <button type="button" id="selCalRotate" class="mt-1 text-xs underline" style="color: var(--gk-warning);">Rotate subscription token</button>
        </div>
      </div>
    </aside>

    <!-- Main Calendar Area -->
    <section class="lg:col-span-9">
      <div class="gk-card-glow rounded-lg overflow-hidden">
        <!-- Toolbar -->
        <div class="p-4 border-b flex flex-wrap items-center justify-between gap-3" style="border-color: var(--gk-border-default);">
          <div class="flex items-center gap-2">
            <button type="button" id="btnPrev" class="gk-btn-secondary text-xs py-1.5 px-3">&larr;</button>
            <button type="button" id="btnToday" class="gk-btn-secondary text-xs py-1.5 px-3">Today</button>
            <button type="button" id="btnNext" class="gk-btn-secondary text-xs py-1.5 px-3">&rarr;</button>
            <h2 id="rangeTitle" class="ml-2 text-lg font-semibold" style="color: var(--gk-text-primary);"></h2>
          </div>
          <div class="inline-flex rounded-md overflow-hidden border" style="border-color: var(--gk-border-default);" role="group" aria-label="Calendar view">
            <button type="button" data-view="day" class="cal-view-btn px-3 py-1.5 text-xs font-medium">Day</button>
            <button type="button" data-view="week" class="cal-view-btn px-3 py-1.5 text-xs font-medium">Week</button>
            <button type="button" data-view="month" class="cal-view-btn px-3 py-1.5 text-xs font-medium">Month</button>
          </div>
        </div>

        <!-- Grid container -->
        <div id="calendarGrid" class="p-4 overflow-x-auto"></div>
      </div>
    </section>
  </div>
</div>

<!-- Calendar Create / Edit Modal -->
<div id="calendarModal" class="hidden fixed inset-0 z-50 flex items-center justify-center p-4" style="background: rgba(0,0,0,0.65);">
  <div class="gk-card-glow rounded-lg w-full max-w-lg p-6 space-y-4">
    <div class="flex items-center justify-between">
      <h3 id="calModalHeading" class="text-lg font-semibold" style="color: var(--gk-text-primary);">New Calendar</h3>
      <button type="button" onclick="closeCalModal()" class="text-sm" style="color: var(--gk-text-muted);">&times;</button>
    </div>
    <form id="calendarForm" class="space-y-4">
      <input type="hidden" id="calId" />
      <div>
        <label for="calName" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Calendar Name</label>
        <input id="calName" type="text" required class="gk-input-neon w-full" placeholder="Support On-Call" />
      </div>
      <div class="grid grid-cols-2 gap-4">
        <div>
          <label for="calGroup" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Owning Team / Group</label>
          <select id="calGroup" class="gk-select-neon w-full"></select>
        </div>
        <div>
          <label for="calColor" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Color</label>
          <input id="calColor" type="color" value="#3b82f6" class="h-10 w-full rounded cursor-pointer" style="background: var(--gk-bg-surface); border: 1px solid var(--gk-border-default);" />
        </div>
      </div>
      <div id="calShareFields" class="hidden space-y-3 pt-2 border-t" style="border-color: var(--gk-border-default);">
        <div>
          <label class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Share with Agent (User ID : ro|rw, comma separated e.g. 2:rw,3:ro)</label>
          <input id="calShareUsers" type="text" class="gk-input-neon w-full text-xs" placeholder="2:rw, 3:ro" />
        </div>
        <div>
          <label class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Share with Group (Group ID : ro|rw, comma separated e.g. 1:ro)</label>
          <input id="calShareGroups" type="text" class="gk-input-neon w-full text-xs" placeholder="1:ro" />
        </div>
        <div>
          <label class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Ticket Escalation Sync Rule Field</label>
          <select id="calEscField" class="gk-select-neon w-full text-xs">
            <option value="">Disabled</option>
            <option value="escalation_time">Any Escalation Time</option>
            <option value="escalation_response_time">First Response Escalation</option>
            <option value="escalation_update_time">Update Escalation</option>
            <option value="escalation_solution_time">Solution Escalation</option>
          </select>
        </div>
      </div>
      <div id="calErr" class="hidden text-xs p-2 rounded" style="color: var(--gk-error); background: rgba(239,68,68,0.1);"></div>
      <div class="flex justify-end gap-2 pt-2">
        <button type="button" onclick="closeCalModal()" class="gk-btn-secondary">Cancel</button>
        <button type="submit" class="gk-btn-neon">Save Calendar</button>
      </div>
    </form>
  </div>
</div>

<!-- Appointment Create / Edit Modal -->
<div id="apptModal" class="hidden fixed inset-0 z-50 flex items-center justify-center p-4" style="background: rgba(0,0,0,0.65);">
  <div class="gk-card-glow rounded-lg w-full max-w-xl p-6 space-y-4 max-h-[90vh] overflow-y-auto">
    <div class="flex items-center justify-between">
      <h3 id="apptModalHeading" class="text-lg font-semibold" style="color: var(--gk-text-primary);">New Appointment</h3>
      <button type="button" onclick="closeApptModal()" class="text-sm" style="color: var(--gk-text-muted);">&times;</button>
    </div>
    <form id="apptForm" class="space-y-4">
      <input type="hidden" id="apptId" />
      <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div>
          <label for="apptCalendar" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Calendar</label>
          <select id="apptCalendar" required class="gk-select-neon w-full"></select>
        </div>
        <div>
          <label for="apptTitle" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Title</label>
          <input id="apptTitle" type="text" required class="gk-input-neon w-full" placeholder="Customer review call" />
        </div>
      </div>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div>
          <label for="apptStart" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Start</label>
          <input id="apptStart" type="datetime-local" required class="gk-input-neon w-full" />
        </div>
        <div>
          <label for="apptEnd" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">End</label>
          <input id="apptEnd" type="datetime-local" required class="gk-input-neon w-full" />
        </div>
      </div>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div>
          <label for="apptTicket" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Linked Ticket (optional)</label>
          <select id="apptTicket" class="gk-select-neon w-full"><option value="">None</option></select>
        </div>
        <div>
          <label for="apptNotify" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Reminder</label>
          <select id="apptNotify" class="gk-select-neon w-full">
            <option value="0">None</option>
            <option value="15">15 minutes before</option>
            <option value="30">30 minutes before</option>
            <option value="60">1 hour before</option>
            <option value="1440">1 day before</option>
          </select>
        </div>
      </div>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div>
          <label for="apptLocation" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Location</label>
          <input id="apptLocation" type="text" class="gk-input-neon w-full" placeholder="Bridge / Meeting Room" />
        </div>
        <div class="flex items-center pt-5">
          <input id="apptAllDay" type="checkbox" class="h-4 w-4 rounded" style="accent-color: var(--gk-primary);" />
          <label for="apptAllDay" class="ml-2 text-xs font-medium" style="color: var(--gk-text-secondary);">All day</label>
        </div>
      </div>
      <div class="grid grid-cols-3 gap-3 pt-2 border-t" style="border-color: var(--gk-border-default);">
        <div>
          <label for="apptRecur" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Recurrence</label>
          <select id="apptRecur" class="gk-select-neon w-full text-xs">
            <option value="">Does not repeat</option>
            <option value="Daily">Daily</option>
            <option value="Weekly">Weekly</option>
            <option value="Monthly">Monthly</option>
          </select>
        </div>
        <div>
          <label for="apptRecurInterval" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Every N</label>
          <input id="apptRecurInterval" type="number" min="1" value="1" class="gk-input-neon w-full text-xs" />
        </div>
        <div>
          <label for="apptRecurCount" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Occurrences</label>
          <input id="apptRecurCount" type="number" min="0" value="0" class="gk-input-neon w-full text-xs" placeholder="0 = open" />
        </div>
      </div>
      <div>
        <label for="apptDesc" class="block text-xs font-medium mb-1" style="color: var(--gk-text-secondary);">Description</label>
        <textarea id="apptDesc" rows="2" class="gk-input-neon w-full"></textarea>
      </div>
      <div id="apptErr" class="hidden text-xs p-2 rounded" style="color: var(--gk-error); background: rgba(239,68,68,0.1);"></div>
      <div class="flex flex-wrap justify-between items-center gap-2 pt-2">
        <div class="flex gap-2">
          <button type="button" id="btnDeleteAppt" class="hidden gk-btn-secondary text-xs" style="color: var(--gk-error);">Delete</button>
          <a id="btnExportAppt" href="#" class="hidden gk-btn-secondary text-xs">Download .ics</a>
        </div>
        <div class="flex gap-2 ml-auto">
          <button type="button" onclick="closeApptModal()" class="gk-btn-secondary">Cancel</button>
          <button type="submit" class="gk-btn-neon">Save Appointment</button>
        </div>
      </div>
    </form>
  </div>
</div>

<script>
(function() {
  const state = {
    view: 'month',
    cursor: new Date(),
    calendars: [],
    selectedCalIDs: new Set(),
    activeCalID: 0,
    appointments: [],
    options: { groups: [], users: [], queues: [], tickets: [] }
  };

  function pad(n) { return String(n).padStart(2, '0'); }
  function ymd(d) { return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()); }
  function toLocalInput(iso) {
    if (!iso) return '';
    return iso.replace(' ', 'T').slice(0, 16);
  }
  async function api(url, opts) {
    const res = await fetch(url, Object.assign({ headers: { 'Content-Type': 'application/json' }, credentials: 'same-origin' }, opts || {}));
    const data = await res.json().catch(() => ({}));
    if (!res.ok || data.error) throw new Error(data.error || res.statusText);
    return data;
  }

  function viewRange() {
    const d = new Date(state.cursor.getFullYear(), state.cursor.getMonth(), state.cursor.getDate());
    if (state.view === 'day') {
      const start = new Date(d);
      const end = new Date(d); end.setDate(end.getDate() + 1);
      return { start, end, label: d.toLocaleDateString(undefined, { weekday: 'long', year: 'numeric', month: 'long', day: 'numeric' }) };
    }
    if (state.view === 'week') {
      const day = d.getDay();
      const diff = (day === 0 ? -6 : 1 - day);
      const start = new Date(d); start.setDate(d.getDate() + diff);
      const end = new Date(start); end.setDate(start.getDate() + 7);
      const endDisp = new Date(end); endDisp.setDate(end.getDate() - 1);
      return { start, end, label: ymd(start) + ' \u2013 ' + ymd(endDisp) };
    }
    const first = new Date(d.getFullYear(), d.getMonth(), 1);
    const offset = first.getDay() === 0 ? 6 : first.getDay() - 1;
    const start = new Date(first); start.setDate(first.getDate() - offset);
    const end = new Date(start); end.setDate(start.getDate() + 42);
    return { start, end, label: d.toLocaleDateString(undefined, { year: 'numeric', month: 'long' }) };
  }

  function renderViewButtons() {
    document.querySelectorAll('.cal-view-btn').forEach(btn => {
      const active = btn.dataset.view === state.view;
      btn.style.background = active ? 'var(--gk-primary)' : 'var(--gk-bg-surface)';
      btn.style.color = active ? '#ffffff' : 'var(--gk-text-secondary)';
    });
  }

  function renderCalendarSidebar() {
    const list = document.getElementById('calendarList');
    if (!state.calendars.length) {
      list.innerHTML = '<p class="text-xs" style="color: var(--gk-text-muted);">No calendars yet. Create one to start scheduling.</p>';
      document.getElementById('selectedCalCard').classList.add('hidden');
      return;
    }
    list.innerHTML = '';
    state.calendars.forEach(cal => {
      const row = document.createElement('div');
      row.className = 'flex items-center justify-between gap-2 p-2 rounded cursor-pointer';
      row.style.background = state.activeCalID === cal.id ? 'var(--gk-bg-surface)' : 'transparent';

      const left = document.createElement('label');
      left.className = 'flex items-center gap-2 cursor-pointer flex-1 min-w-0';
      const cb = document.createElement('input');
      cb.type = 'checkbox';
      cb.checked = state.selectedCalIDs.has(cal.id);
      cb.style.accentColor = cal.color || '#3b82f6';
      cb.addEventListener('change', () => {
        if (cb.checked) state.selectedCalIDs.add(cal.id); else state.selectedCalIDs.delete(cal.id);
        loadAppointments();
      });
      const dot = document.createElement('span');
      dot.className = 'w-2.5 h-2.5 rounded-full flex-shrink-0';
      dot.style.background = cal.color || '#3b82f6';
      const name = document.createElement('span');
      name.className = 'truncate font-medium';
      name.style.color = 'var(--gk-text-primary)';
      name.textContent = cal.name;
      left.append(cb, dot, name);

      const badge = document.createElement('span');
      badge.className = 'text-[10px] px-1.5 py-0.5 rounded';
      badge.style.background = 'var(--gk-bg-tertiary)';
      badge.style.color = 'var(--gk-text-muted)';
      badge.textContent = cal.access.toUpperCase();

      row.append(left, badge);
      row.addEventListener('click', (e) => {
        if (e.target === cb) return;
        selectCalendar(cal);
      });
      list.appendChild(row);
    });
    const active = state.calendars.find(c => c.id === state.activeCalID) || state.calendars[0];
    if (active) selectCalendar(active);
  }

  function selectCalendar(cal) {
    state.activeCalID = cal.id;
    const card = document.getElementById('selectedCalCard');
    card.classList.remove('hidden');
    document.getElementById('selCalTitle').textContent = cal.name + ' (' + cal.access.toUpperCase() + ')';
    document.getElementById('selCalExport').href = '/api/plugins/calendar/calendars/' + cal.id + '/export.ics';
    document.getElementById('selCalSubURL').value = window.location.origin + cal.subscribe_path;
    document.getElementById('selCalShare').disabled = cal.access !== 'rw';
    document.getElementById('selCalSync').disabled = cal.access !== 'rw';
    document.getElementById('selCalRotate').style.display = cal.access === 'rw' ? 'inline-block' : 'none';
  }

  function apptPill(ap) {
    const el = document.createElement('button');
    el.type = 'button';
    el.className = 'w-full text-left text-xs px-2 py-1 rounded truncate block transition-opacity hover:opacity-85';
    el.style.background = 'var(--gk-bg-surface)';
    el.style.borderLeft = '3px solid ' + (ap.calendar_color || '#3b82f6');
    el.style.color = 'var(--gk-text-primary)';
    const prefix = ap.all_day ? 'All day' : (ap.start_time || '').slice(11, 16);
    const ticketTag = ap.ticket_number ? ' [#' + ap.ticket_number + ']' : '';
    const recurTag = ap.recurring ? ' \u21bb' : '';
    el.textContent = prefix + ' ' + ap.title + ticketTag + recurTag;
    el.addEventListener('click', (e) => { e.stopPropagation(); openEditAppt(ap); });
    return el;
  }

  function renderGrid() {
    renderViewButtons();
    const { start, end, label } = viewRange();
    document.getElementById('rangeTitle').textContent = label;
    const grid = document.getElementById('calendarGrid');
    grid.innerHTML = '';

    if (state.view === 'month') {
      const header = document.createElement('div');
      header.className = 'grid grid-cols-7 gap-px mb-1 text-center text-xs font-medium';
      header.style.color = 'var(--gk-text-muted)';
      ['Mon','Tue','Wed','Thu','Fri','Sat','Sun'].forEach(dn => {
        const c = document.createElement('div'); c.className = 'py-1'; c.textContent = dn; header.appendChild(c);
      });
      grid.appendChild(header);

      const cells = document.createElement('div');
      cells.className = 'grid grid-cols-7 gap-1';
      for (let i = 0; i < 42; i++) {
        const d = new Date(start); d.setDate(start.getDate() + i);
        const key = ymd(d);
        const cell = document.createElement('div');
        cell.className = 'min-h-[96px] p-1.5 rounded border flex flex-col gap-1';
        cell.style.borderColor = 'var(--gk-border-default)';
        cell.style.background = d.getMonth() === state.cursor.getMonth() ? 'transparent' : 'rgba(128,128,128,0.06)';
        const dayNum = document.createElement('div');
        dayNum.className = 'text-xs font-semibold flex justify-between';
        dayNum.style.color = key === ymd(new Date()) ? 'var(--gk-primary)' : 'var(--gk-text-secondary)';
        dayNum.textContent = d.getDate();
        cell.appendChild(dayNum);

        state.appointments.filter(a => (a.occurrence_date || (a.start_time || '').slice(0, 10)) === key).forEach(a => {
          cell.appendChild(apptPill(a));
        });
        cell.addEventListener('click', () => openNewApptOnDate(key));
        cells.appendChild(cell);
      }
      grid.appendChild(cells);
      return;
    }

    if (state.view === 'week') {
      const cols = document.createElement('div');
      cols.className = 'grid grid-cols-1 md:grid-cols-7 gap-2';
      for (let i = 0; i < 7; i++) {
        const d = new Date(start); d.setDate(start.getDate() + i);
        const key = ymd(d);
        const col = document.createElement('div');
        col.className = 'min-h-[260px] p-2 rounded border space-y-2';
        col.style.borderColor = 'var(--gk-border-default)';
        const hdr = document.createElement('div');
        hdr.className = 'text-xs font-semibold pb-1 border-b';
        hdr.style.borderColor = 'var(--gk-border-default)';
        hdr.style.color = key === ymd(new Date()) ? 'var(--gk-primary)' : 'var(--gk-text-primary)';
        hdr.textContent = d.toLocaleDateString(undefined, { weekday: 'short', month: 'short', day: 'numeric' });
        col.appendChild(hdr);
        state.appointments.filter(a => (a.occurrence_date || (a.start_time || '').slice(0, 10)) === key).forEach(a => {
          col.appendChild(apptPill(a));
        });
        col.addEventListener('click', () => openNewApptOnDate(key));
        cols.appendChild(col);
      }
      grid.appendChild(cols);
      return;
    }

    // Day view
    const dayKey = ymd(start);
    const list = document.createElement('div');
    list.className = 'space-y-2';
    const dayItems = state.appointments.filter(a => (a.occurrence_date || (a.start_time || '').slice(0, 10)) === dayKey);
    if (!dayItems.length) {
      list.innerHTML = '<div class="p-8 text-center text-sm" style="color: var(--gk-text-muted);">No appointments scheduled for ' + dayKey + '. Click "+ New Appointment" to schedule one.</div>';
    } else {
      dayItems.forEach(ap => {
        const card = document.createElement('div');
        card.className = 'p-3 rounded border flex flex-wrap items-center justify-between gap-3 cursor-pointer';
        card.style.borderColor = 'var(--gk-border-default)';
        card.style.borderLeft = '4px solid ' + (ap.calendar_color || '#3b82f6');
        const info = document.createElement('div');
        info.innerHTML = '<div class="font-semibold text-sm" style="color: var(--gk-text-primary);">' + escapeHTML(ap.title) + '</div>' +
          '<div class="text-xs" style="color: var(--gk-text-muted);">' + escapeHTML(ap.start_time.replace('T', ' ')) + ' \u2013 ' + escapeHTML(ap.end_time.replace('T', ' ')) + (ap.location ? ' · ' + escapeHTML(ap.location) : '') + '</div>';
        const links = document.createElement('div');
        links.className = 'flex items-center gap-2';
        if (ap.ticket_id > 0) {
          const tk = document.createElement('a');
          tk.href = '/ticket/' + ap.ticket_id;
          tk.className = 'gk-badge gk-badge-accent text-xs';
          tk.textContent = '#' + ap.ticket_number;
          tk.addEventListener('click', e => e.stopPropagation());
          links.appendChild(tk);
        }
        card.append(info, links);
        card.addEventListener('click', () => openEditAppt(ap));
        list.appendChild(card);
      });
    }
    grid.appendChild(list);
  }

  function escapeHTML(s) {
    const d = document.createElement('div');
    d.textContent = s || '';
    return d.innerHTML;
  }

  async function loadOptions() {
    const opt = await api('/api/plugins/calendar/options');
    state.options = opt;
    const grpSel = document.getElementById('calGroup');
    grpSel.innerHTML = '';
    (opt.groups || []).forEach(g => {
      const o = document.createElement('option'); o.value = g.id; o.textContent = g.name; grpSel.appendChild(o);
    });
    const tSel = document.getElementById('apptTicket');
    tSel.innerHTML = '<option value="">None</option>';
    (opt.tickets || []).forEach(t => {
      const o = document.createElement('option'); o.value = t.id; o.textContent = '#' + t.tn + ' \u2014 ' + t.title; tSel.appendChild(o);
    });
  }

  async function loadCalendars() {
    const data = await api('/api/plugins/calendar/calendars');
    state.calendars = data.calendars || [];
    if (state.selectedCalIDs.size === 0) {
      state.calendars.forEach(c => state.selectedCalIDs.add(c.id));
    }
    const calSel = document.getElementById('apptCalendar');
    calSel.innerHTML = '';
    state.calendars.filter(c => c.access === 'rw').forEach(c => {
      const o = document.createElement('option'); o.value = c.id; o.textContent = c.name; calSel.appendChild(o);
    });
    renderCalendarSidebar();
    await loadAppointments();
  }

  async function loadAppointments() {
    const { start, end } = viewRange();
    const ids = Array.from(state.selectedCalIDs).join(',');
    if (!ids) {
      state.appointments = [];
      renderGrid();
      return;
    }
    const qs = new URLSearchParams({ start: ymd(start) + ' 00:00:00', end: ymd(end) + ' 00:00:00', calendar_ids: ids });
    const data = await api('/api/plugins/calendar/appointments?' + qs.toString());
    state.appointments = data.appointments || [];
    renderGrid();
  }

  function openNewCalendar() {
    document.getElementById('calId').value = '';
    document.getElementById('calModalHeading').textContent = 'New Calendar';
    document.getElementById('calName').value = '';
    document.getElementById('calColor').value = '#3b82f6';
    document.getElementById('calShareFields').classList.add('hidden');
    document.getElementById('calErr').classList.add('hidden');
    document.getElementById('calendarModal').classList.remove('hidden');
  }

  function openEditCalendar(cal) {
    document.getElementById('calId').value = cal.id;
    document.getElementById('calModalHeading').textContent = 'Calendar Settings & Sharing';
    document.getElementById('calName').value = cal.name;
    document.getElementById('calGroup').value = cal.group_id;
    document.getElementById('calColor').value = cal.color || '#3b82f6';
    document.getElementById('calShareFields').classList.remove('hidden');
    document.getElementById('calShareUsers').value = (cal.shared_users || []).map(x => x.user_id + ':' + x.permission).join(', ');
    document.getElementById('calShareGroups').value = (cal.shared_groups || []).map(x => x.group_id + ':' + x.permission).join(', ');
    document.getElementById('calEscField').value = (cal.escalation_rules && cal.escalation_rules[0]) ? cal.escalation_rules[0].escalation_field : '';
    document.getElementById('calErr').classList.add('hidden');
    document.getElementById('calendarModal').classList.remove('hidden');
  }
  window.closeCalModal = () => document.getElementById('calendarModal').classList.add('hidden');

  function openNewApptOnDate(dateKey) {
    document.getElementById('apptId').value = '';
    document.getElementById('apptModalHeading').textContent = 'New Appointment';
    if (state.activeCalID) {
      const calEl = document.getElementById('apptCalendar');
      if (calEl && calEl.querySelector('option[value="' + state.activeCalID + '"]')) {
        calEl.value = String(state.activeCalID);
      }
    }
    document.getElementById('apptTitle').value = '';
    document.getElementById('apptStart').value = dateKey + 'T09:00';
    document.getElementById('apptEnd').value = dateKey + 'T10:00';
    document.getElementById('apptTicket').value = '';
    document.getElementById('apptNotify').value = '15';
    document.getElementById('apptLocation').value = '';
    document.getElementById('apptAllDay').checked = false;
    document.getElementById('apptRecur').value = '';
    document.getElementById('apptRecurInterval').value = '1';
    document.getElementById('apptRecurCount').value = '0';
    document.getElementById('apptDesc').value = '';
    document.getElementById('btnDeleteAppt').classList.add('hidden');
    document.getElementById('btnExportAppt').classList.add('hidden');
    document.getElementById('apptErr').classList.add('hidden');
    document.getElementById('apptModal').classList.remove('hidden');
  }

  function openEditAppt(ap) {
    document.getElementById('apptId').value = ap.parent_appointment_id || ap.id;
    document.getElementById('apptModalHeading').textContent = 'Edit Appointment';
    document.getElementById('apptCalendar').value = ap.calendar_id;
    document.getElementById('apptTitle').value = ap.title;
    document.getElementById('apptStart').value = toLocalInput(ap.start_time);
    document.getElementById('apptEnd').value = toLocalInput(ap.end_time);
    document.getElementById('apptTicket').value = ap.ticket_id ? String(ap.ticket_id) : '';
    document.getElementById('apptNotify').value = String(ap.notify_before_minutes || 0);
    document.getElementById('apptLocation').value = ap.location || '';
    document.getElementById('apptAllDay').checked = !!ap.all_day;
    document.getElementById('apptRecur').value = ap.recur_type || '';
    document.getElementById('apptRecurInterval').value = ap.recur_interval || 1;
    document.getElementById('apptRecurCount').value = ap.recur_count || 0;
    document.getElementById('apptDesc').value = ap.description || '';
    const delBtn = document.getElementById('btnDeleteAppt');
    delBtn.classList.toggle('hidden', !ap.can_edit);
    const expBtn = document.getElementById('btnExportAppt');
    expBtn.href = '/api/plugins/calendar/appointments/' + (ap.parent_appointment_id || ap.id) + '/export.ics';
    expBtn.classList.remove('hidden');
    document.getElementById('apptErr').classList.add('hidden');
    document.getElementById('apptModal').classList.remove('hidden');
  }
  window.closeApptModal = () => document.getElementById('apptModal').classList.add('hidden');

  function parseSharePairs(str, keyName) {
    return (str || '').split(',').map(s => s.trim()).filter(Boolean).map(p => {
      const parts = p.split(':');
      if (parts.length !== 2) return null;
      const id = parseInt(parts[0].trim(), 10);
      const perm = parts[1].trim().toLowerCase();
      if (!id || (perm !== 'ro' && perm !== 'rw')) return null;
      return { [keyName]: id, permission: perm };
    }).filter(Boolean);
  }

  document.getElementById('calendarForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const id = document.getElementById('calId').value;
    const body = {
      name: document.getElementById('calName').value,
      group_id: parseInt(document.getElementById('calGroup').value, 10),
      color: document.getElementById('calColor').value
    };
    try {
      if (!id) {
        const res = await api('/api/plugins/calendar/calendars', { method: 'POST', body: JSON.stringify(body) });
        if (res.calendar) {
          state.selectedCalIDs.add(res.calendar.id);
          state.activeCalID = res.calendar.id;
        }
      } else {
        await api('/api/plugins/calendar/calendars/' + id, { method: 'PUT', body: JSON.stringify(body) });
        await api('/api/plugins/calendar/calendars/' + id + '/share', {
          method: 'PUT',
          body: JSON.stringify({
            shared_users: parseSharePairs(document.getElementById('calShareUsers').value, 'user_id'),
            shared_groups: parseSharePairs(document.getElementById('calShareGroups').value, 'group_id')
          })
        });
        const escField = document.getElementById('calEscField').value;
        const rules = escField ? [{ id: 'default-esc', escalation_field: escField, duration_minutes: 30, notify_before_minutes: 15 }] : [];
        await api('/api/plugins/calendar/calendars/' + id + '/escalation-rules', {
          method: 'PUT',
          body: JSON.stringify({ escalation_rules: rules })
        });
      }
      closeCalModal();
      await loadCalendars();
    } catch (err) {
      const el = document.getElementById('calErr'); el.textContent = err.message; el.classList.remove('hidden');
    }
  });

  document.getElementById('apptForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const id = document.getElementById('apptId').value;
    const body = {
      calendar_id: parseInt(document.getElementById('apptCalendar').value, 10),
      title: document.getElementById('apptTitle').value,
      start_time: document.getElementById('apptStart').value,
      end_time: document.getElementById('apptEnd').value,
      all_day: document.getElementById('apptAllDay').checked,
      location: document.getElementById('apptLocation').value,
      description: document.getElementById('apptDesc').value,
      ticket_id: parseInt(document.getElementById('apptTicket').value || '0', 10),
      notify_before_minutes: parseInt(document.getElementById('apptNotify').value || '0', 10),
      recurring: !!document.getElementById('apptRecur').value,
      recur_type: document.getElementById('apptRecur').value,
      recur_interval: parseInt(document.getElementById('apptRecurInterval').value || '1', 10),
      recur_count: parseInt(document.getElementById('apptRecurCount').value || '0', 10)
    };
    try {
      if (!id) {
        await api('/api/plugins/calendar/appointments', { method: 'POST', body: JSON.stringify(body) });
      } else {
        await api('/api/plugins/calendar/appointments/' + id, { method: 'PUT', body: JSON.stringify(body) });
      }
      closeApptModal();
      await loadAppointments();
    } catch (err) {
      const el = document.getElementById('apptErr'); el.textContent = err.message; el.classList.remove('hidden');
    }
  });

  document.getElementById('btnDeleteAppt').addEventListener('click', async () => {
    const id = document.getElementById('apptId').value;
    if (!id) return;
    await api('/api/plugins/calendar/appointments/' + id, { method: 'DELETE' });
    closeApptModal();
    await loadAppointments();
  });

  document.getElementById('btnNewCalendar').addEventListener('click', openNewCalendar);
  document.getElementById('btnNewAppt').addEventListener('click', () => openNewApptOnDate(ymd(state.cursor)));
  document.getElementById('btnRefreshCal').addEventListener('click', loadCalendars);
  document.getElementById('selCalShare').addEventListener('click', () => {
    const cal = state.calendars.find(c => c.id === state.activeCalID);
    if (cal) openEditCalendar(cal);
  });
  document.getElementById('selCalSync').addEventListener('click', async () => {
    if (!state.activeCalID) return;
    await api('/api/plugins/calendar/calendars/' + state.activeCalID + '/sync-escalations', { method: 'POST', body: '{}' });
    await loadAppointments();
  });
  document.getElementById('selCalCopySub').addEventListener('click', () => {
    const inp = document.getElementById('selCalSubURL');
    inp.select();
    navigator.clipboard?.writeText(inp.value).catch(() => {});
  });
  document.getElementById('selCalRotate').addEventListener('click', async () => {
    if (!state.activeCalID) return;
    await api('/api/plugins/calendar/calendars/' + state.activeCalID + '/rotate-token', { method: 'POST', body: '{}' });
    await loadCalendars();
  });

  document.getElementById('btnToday').addEventListener('click', () => { state.cursor = new Date(); loadAppointments(); });
  document.getElementById('btnPrev').addEventListener('click', () => {
    if (state.view === 'day') state.cursor.setDate(state.cursor.getDate() - 1);
    else if (state.view === 'week') state.cursor.setDate(state.cursor.getDate() - 7);
    else state.cursor.setMonth(state.cursor.getMonth() - 1);
    loadAppointments();
  });
  document.getElementById('btnNext').addEventListener('click', () => {
    if (state.view === 'day') state.cursor.setDate(state.cursor.getDate() + 1);
    else if (state.view === 'week') state.cursor.setDate(state.cursor.getDate() + 7);
    else state.cursor.setMonth(state.cursor.getMonth() + 1);
    loadAppointments();
  });
  document.querySelectorAll('.cal-view-btn').forEach(btn => {
    btn.addEventListener('click', () => { state.view = btn.dataset.view; loadAppointments(); });
  });

  (async function init() {
    await loadOptions();
    await loadCalendars();
  })();
})();
</script>
`
