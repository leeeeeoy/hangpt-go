export function createAdminPanel(getToken, endSession) {
  const panel = document.querySelector('#admin');
  const refreshButton = document.querySelector('#refresh-logs');
  const search = document.querySelector('#log-search');
  const statusFilter = document.querySelector('#log-status-filter');
  const summary = document.querySelector('#request-summary');
  const requestTable = document.querySelector('#request-table');
  const requestRows = document.querySelector('#request-rows');
  const peer = document.querySelector('#current-peer');
  const rulesStatus = document.querySelector('#rules-status');
  const ruleList = document.querySelector('#rule-list');
  const ruleForm = document.querySelector('#rule-form');
  const ruleInput = document.querySelector('#rule-cidr');
  const addButton = document.querySelector('#add-rule');
  const timeFormat = new Intl.DateTimeFormat('ko-KR', {
    month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23',
  });
  let controller;
  let requests = [];

  async function request(path, signal, options = {}) {
    const response = await fetch(path, {
      ...options,
      signal,
      headers: { ...options.headers, Authorization: `Bearer ${getToken()}` },
    });
    if (signal.aborted) throw signal.reason;
    if (response.status === 401 || response.status === 403) {
      endSession(response.status === 401 ? '다시 로그인해 주세요.' : '관리 권한을 확인할 수 없습니다.');
      throw signal.reason;
    }
    if (!response.ok) {
      throw new Error(String(response.status));
    }
    return response.status === 204 ? null : response.json();
  }

  function renderLogs() {
    const text = search.value.trim().toLowerCase();
    const status = statusFilter.value;
    const filtered = requests.filter((entry) => {
      const matchesText = `${entry.path} ${entry.request_id}`.toLowerCase().includes(text);
      return matchesText && String(entry.status).startsWith(status);
    });
    summary.textContent = filtered.length ? `${filtered.length}건 표시 / ${requests.length}건` : '표시할 요청이 없습니다.';
    requestTable.hidden = filtered.length === 0;
    requestRows.replaceChildren(...filtered.map((entry) => {
      const row = document.createElement('tr');
      const values = [timeFormat.format(new Date(entry.time)), entry.method, entry.status, entry.path, `${entry.duration_ms.toFixed(2)} ms`, entry.request_id];
      for (const value of values) {
        const cell = row.insertCell();
        cell.textContent = value;
      }
      row.cells[2].className = `status-code status-${Math.floor(entry.status / 100)}xx`;
      return row;
    }));
  }

  async function loadLogs(signal) {
    refreshButton.disabled = true;
    summary.textContent = '요청 로그를 불러오는 중…';
    try {
      const entries = await request('/admin/requests', signal);
      if (signal.aborted) return;
      requests = entries;
      renderLogs();
    } catch {
      if (!signal.aborted) summary.textContent = '요청 로그를 불러오지 못했습니다. 다시 새로고침해 주세요.';
    } finally {
      if (!signal.aborted) refreshButton.disabled = false;
    }
  }

  async function loadRules(signal) {
    const { client_ip, rules } = await request('/admin/access-rules', signal);
    if (signal.aborted) return;
    peer.textContent = client_ip;
    ruleList.replaceChildren(...rules.map(({ id, cidr }) => {
      const row = document.createElement('li');
      const network = document.createElement('code');
      network.textContent = cidr;
      const remove = document.createElement('button');
      remove.className = 'secondary';
      remove.type = 'button';
      remove.dataset.ruleId = id;
      remove.setAttribute('aria-label', `${cidr} 차단 해제`);
      remove.textContent = '해제';
      row.append(network, remove);
      return row;
    }));
    rulesStatus.textContent = rules.length ? `${rules.length}개 차단 규칙` : '등록된 차단 규칙이 없습니다.';
    addButton.disabled = false;
  }

  function setRuleBusy(busy) {
    addButton.disabled = busy;
    for (const button of ruleList.querySelectorAll('button')) button.disabled = busy;
  }

  async function changeRule(path, options, onSaved) {
    const signal = controller.signal;
    if (addButton.disabled) return;
    setRuleBusy(true);
    rulesStatus.textContent = '차단 규칙을 변경하는 중…';
    try {
      await request(path, signal, options);
      if (signal.aborted) return;
      onSaved();
      await loadRules(signal);
      void loadLogs(signal);
    } catch (error) {
      if (signal.aborted) return;
      const messages = {
        '400': 'IPv4 또는 IPv6 주소를 CIDR 형식으로 입력해 주세요.',
        '404': '이미 해제된 규칙입니다.',
        '409': '이미 등록된 CIDR입니다.',
        '422': '현재 연결 IP가 포함된 범위는 차단할 수 없습니다.',
      };
      rulesStatus.textContent = messages[error.message] || '규칙을 반영할 수 없습니다. 화면을 다시 열어 상태를 확인해 주세요.';
    } finally {
      if (!signal.aborted) setRuleBusy(false);
    }
  }

  refreshButton.addEventListener('click', () => void loadLogs(controller.signal));
  search.addEventListener('input', renderLogs);
  statusFilter.addEventListener('change', renderLogs);
  ruleForm.addEventListener('submit', (event) => {
    event.preventDefault();
    void changeRule('/admin/access-rules', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ cidr: ruleInput.value }),
    }, () => ruleForm.reset());
  });
  ruleList.addEventListener('click', (event) => {
    const button = event.target.closest('button[data-rule-id]');
    if (button) void changeRule(`/admin/access-rules/${button.dataset.ruleId}`, { method: 'DELETE' }, () => ruleInput.focus());
  });

  return {
    open() {
      controller = new AbortController();
      const signal = controller.signal;
      panel.hidden = false;
      panel.querySelector('h1').focus();
      rulesStatus.textContent = '차단 규칙을 불러오는 중…';
      void loadLogs(signal);
      void loadRules(signal).catch(() => {
        if (!signal.aborted) rulesStatus.textContent = '차단 규칙을 불러오지 못했습니다. 화면을 다시 열어 주세요.';
      });
    },
    close() {
      controller?.abort();
      panel.hidden = true;
      peer.textContent = '';
      ruleList.replaceChildren();
      ruleForm.reset();
      addButton.disabled = true;
      requests = [];
      renderLogs();
    },
  };
}
