const runsSelect = document.querySelector('#runs');
const detailsPane = document.querySelector('#details');
const eventsPane = document.querySelector('#events');
const statusLine = document.querySelector('#status');
const runIDRow = document.querySelector('#run-id-row');
const runIDText = document.querySelector('#run-id');
const runTimes = document.querySelector('#run-times');
const copyButton = document.querySelector('#copy-run-id');
const copyStatus = document.querySelector('#copy-status');
const launchSection = document.querySelector('#launch-section');
const benchmarkSelect = document.querySelector('#benchmark');
const benchmarkIDInput = document.querySelector('#benchmark-id');
const modelSelect = document.querySelector('#model');
const customModelField = document.querySelector('#custom-model-field');
const customModelInput = document.querySelector('#custom-model');
const launchButton = document.querySelector('#launch-button');
const launchPreview = document.querySelector('#launch-preview');
const launchStatus = document.querySelector('#launch-status');
const jobStatus = document.querySelector('#job-status');
const catalogStatus = document.querySelector('#catalog-status');
const csrfMeta = document.querySelector('meta[name="csrf-token"]');

const OTHER_MODEL = '__other__';
const POLL_MS = 1000;
const TERMINAL_JOB_STATUSES = new Set(['completed', 'incomplete', 'failed', 'canceled']);
const storedJobID = readStoredJobID();
const state = {
  catalog: null,
  catalogFailed: false,
  launchEnabled: Boolean(csrfMeta),
  launchInFlight: false,
  activeJobID: storedJobID,
  jobActive: Boolean(storedJobID),
  selectedRunID: '',
  selectionToken: 0,
  detailController: null,
  polling: false,
};

function safeText(value) {
  return value === undefined || value === null ? '' : String(value);
}

function shortID(id) {
  return safeText(id).slice(0, 7);
}

function validJobID(id) {
  return /^[A-Za-z0-9_-]{1,128}$/.test(safeText(id));
}

function readStoredJobID() {
  try {
    const id = sessionStorage.getItem('aqp-launch-job');
    return id && validJobID(id) ? id : '';
  } catch (error) {
    return '';
  }
}

function storeJobID(id) {
  try {
    if (validJobID(id)) sessionStorage.setItem('aqp-launch-job', id);
  } catch (error) {
    // Opaque job IDs are optional across reloads; private mode may deny storage.
  }
}

function clearStoredJobID() {
  try {
    sessionStorage.removeItem('aqp-launch-job');
  } catch (error) {
    // Nothing to clear when storage is unavailable.
  }
}

async function getJSON(url, signal) {
  const response = await fetch(url, {
    signal,
    credentials: 'same-origin',
    headers: {Accept: 'application/json'},
  });
  if (!response.ok) {
    const error = new Error('HTTP ' + response.status);
    error.status = response.status;
    throw error;
  }
  return response.json();
}

function connectionError(error) {
  if (error && error.name === 'AbortError') return '';
  return safeText(error && error.message) || 'request failed';
}

function formatTimestamp(value) {
  const seconds = Number(value);
  if (!Number.isFinite(seconds) || seconds <= 0) return 'not recorded';
  const date = new Date(seconds * 1000);
  if (Number.isNaN(date.getTime())) return 'unavailable';
  let zone = 'local time';
  try {
    zone = (typeof Intl !== 'undefined' && Intl.DateTimeFormat().resolvedOptions().timeZone) || zone;
  } catch (error) {
    zone = 'local time';
  }
  return date.toLocaleString() + ' (' + zone + ')';
}

function prefixCounts(runs) {
  const counts = new Map();
  for (const run of runs) {
    const prefix = shortID(run && run.id);
    counts.set(prefix, (counts.get(prefix) || 0) + 1);
  }
  return counts;
}

function runLabel(run, counts) {
  const prefix = shortID(run && run.id);
  if (!counts || counts.get(prefix) <= 1) return prefix;
  const metadata = safeText(run && run.model) || formatTimestamp(run && run.started_at) || safeText(run && run.status);
  return prefix + ' · ' + metadata.slice(0, 24);
}

function renderRuns(runs) {
  const previous = state.selectedRunID || runsSelect.value;
  const counts = prefixCounts(runs);
  runsSelect.replaceChildren();
  for (const run of runs) {
    const option = document.createElement('option');
    option.value = safeText(run.id);
    option.textContent = runLabel(run, counts);
    runsSelect.append(option);
  }
  const selected = runs.some(run => safeText(run.id) === previous)
    ? previous
    : (runs.length ? safeText(runs[0].id) : '');
  if (selected !== state.selectedRunID) {
    state.selectedRunID = selected;
    state.selectionToken++;
    if (state.detailController) state.detailController.abort();
  }
  if (selected) runsSelect.value = selected;
}

function renderRunDetail(detail, events) {
  const id = safeText(detail && detail.id);
  runIDRow.hidden = !id;
  copyButton.hidden = !id;
  runIDText.textContent = id;
  runTimes.textContent = id
    ? 'Started: ' + formatTimestamp(detail.started_at) + ' · Finished: ' + formatTimestamp(detail.finished_at)
    : '';
  detailsPane.textContent = JSON.stringify(detail, null, 2);
  const lines = Array.isArray(events) ? events.map(event => JSON.stringify(event)) : [];
  eventsPane.textContent = lines.join('\n');
}

async function copyRunID() {
  const value = runIDText.textContent;
  if (!value) return;
  try {
    if (typeof navigator !== 'undefined' && navigator.clipboard && navigator.clipboard.writeText) {
      await navigator.clipboard.writeText(value);
    } else {
      const scratch = document.createElement('textarea');
      scratch.value = value;
      scratch.setAttribute('readonly', '');
      scratch.style.position = 'fixed';
      scratch.style.opacity = '0';
      document.body.append(scratch);
      scratch.select();
      const copied = document.execCommand('copy');
      scratch.remove();
      if (!copied) throw new Error('copy unavailable');
    }
    copyStatus.textContent = 'Run ID copied.';
  } catch (error) {
    copyStatus.textContent = 'Copy unavailable; select the ID manually.';
  }
}

function selectedBenchmarkID() {
  return benchmarkIDInput.hidden ? benchmarkSelect.value : benchmarkIDInput.value.trim();
}

function effectiveModel() {
  return modelSelect.value === OTHER_MODEL ? customModelInput.value.trim() : modelSelect.value;
}

function finiteNumber(value) {
  const number = Number(value);
  return Number.isFinite(number) ? number : null;
}

function updateCustomModel() {
  const custom = modelSelect.value === OTHER_MODEL;
  customModelField.hidden = !custom;
  customModelInput.required = custom;
}

function updatePreview() {
  const id = selectedBenchmarkID();
  const benchmarks = state.catalog && Array.isArray(state.catalog.benchmarks) ? state.catalog.benchmarks : [];
  const benchmark = benchmarks.find(entry => safeText(entry.id) === id);
  const lines = [];
  lines.push('Benchmark: ' + (benchmark ? safeText(benchmark.label) : (id || 'not selected')));
  lines.push('Model: ' + (effectiveModel() || 'not selected'));
  if (benchmark) {
    lines.push('Planned runs: ' + safeText(benchmark.planned_runs));
    lines.push('Trials: ' + safeText(benchmark.trials) + ' · concurrency: ' + safeText(benchmark.concurrency));
    const limits = [];
    const cost = finiteNumber(benchmark.max_cost_usd);
    if (cost !== null) limits.push('max cost $' + cost);
    const agent = finiteNumber(benchmark.agent_seconds_limit);
    if (agent !== null) limits.push('agent limit ' + agent + ' s');
    const timeout = finiteNumber(benchmark.timeout_seconds);
    if (timeout !== null) limits.push('evaluation timeout ' + timeout + ' s');
    lines.push('Limits: ' + (limits.length ? limits.join(' · ') : 'none reported'));
  } else {
    lines.push('Planned runs: catalog details unavailable');
    lines.push('Limits: catalog details unavailable');
  }
  launchPreview.textContent = lines.join('\n');
}

function renderCatalog() {
  const catalog = state.catalog;
  const previousBenchmark = benchmarkSelect.value || selectedBenchmarkID();
  const previousModel = modelSelect.value;
  const benchmarks = catalog && Array.isArray(catalog.benchmarks) ? catalog.benchmarks : [];
  const models = catalog && Array.isArray(catalog.models) ? catalog.models : [];

  benchmarkSelect.replaceChildren();
  if (benchmarks.length === 0) {
    const option = document.createElement('option');
    option.value = '';
    option.textContent = 'No benchmarks available';
    benchmarkSelect.append(option);
  } else {
    for (const benchmark of benchmarks) {
      const option = document.createElement('option');
      option.value = safeText(benchmark.id);
      option.textContent = safeText(benchmark.label);
      benchmarkSelect.append(option);
    }
    if (benchmarks.some(benchmark => safeText(benchmark.id) === previousBenchmark)) {
      benchmarkSelect.value = previousBenchmark;
    }
  }
  benchmarkIDInput.hidden = benchmarks.length > 0;

  modelSelect.replaceChildren();
  for (const model of models) {
    const option = document.createElement('option');
    option.value = safeText(model);
    option.textContent = safeText(model);
    modelSelect.append(option);
  }
  const other = document.createElement('option');
  other.value = OTHER_MODEL;
  other.textContent = 'Other';
  modelSelect.append(other);
  if (models.includes(previousModel) && previousModel !== OTHER_MODEL) {
    modelSelect.value = previousModel;
  } else if (customModelInput.value.trim() || models.length === 0) {
    modelSelect.value = OTHER_MODEL;
  } else {
    modelSelect.value = models[0];
  }
  updateCustomModel();
  updatePreview();
}

async function loadCatalog() {
  try {
    const catalog = await getJSON('/api/catalog');
    state.catalog = catalog;
    state.catalogFailed = false;
    state.launchEnabled = Boolean(csrfMeta && catalog.launch_enabled);
    renderCatalog();
    const count = Array.isArray(catalog.benchmarks) ? catalog.benchmarks.length : 0;
    catalogStatus.textContent = 'Catalog: ' + count + ' benchmark' + (count === 1 ? '' : 's')
      + (catalog.model_catalog_available ? '' : ' · manifest models only');
  } catch (error) {
    state.catalog = null;
    state.catalogFailed = true;
    // The CSRF meta tag is present only for launch-enabled dashboards, so it
    // remains a safe fallback signal when /api/catalog is unreachable.
    state.launchEnabled = Boolean(csrfMeta);
    renderCatalog();
    catalogStatus.textContent = 'Catalog unavailable; enter a benchmark ID and model to launch.';
  }
  launchSection.hidden = !state.launchEnabled;
  updatePreview();
}

function renderJob(job) {
  const id = safeText(job && job.job_id);
  if (!id || (state.activeJobID && id !== state.activeJobID)) return;
  const counts = safeText(job.finished_runs) + '/' + safeText(job.planned_runs) + ' runs finished, '
    + safeText(job.completed_runs) + ' completed';
  jobStatus.textContent = 'Job ' + shortID(id) + ': ' + safeText(job.status) + ' · ' + counts
    + (job.error ? ' · error: ' + safeText(job.error) : '');
}

async function refreshJob() {
  if (!state.jobActive || !state.activeJobID) return;
  const jobID = state.activeJobID;
  try {
    const job = await getJSON('/api/jobs/' + encodeURIComponent(jobID));
    if (jobID !== state.activeJobID) return;
    renderJob(job);
    if (TERMINAL_JOB_STATUSES.has(safeText(job.status))) {
      state.jobActive = false;
      clearStoredJobID();
    }
  } catch (error) {
    if (error && error.status === 404) {
      state.jobActive = false;
      clearStoredJobID();
      jobStatus.textContent = 'Job no longer retained by the server.';
    }
  }
}

async function pollOnce() {
  if (state.polling) return;
  state.polling = true;
  try {
    const runs = await getJSON('/api/runs');
    renderRuns(runs);
    const selected = runsSelect.value;
    if (selected) {
      const token = state.selectionToken;
      const controller = new AbortController();
      state.detailController = controller;
      const base = '/api/runs/' + encodeURIComponent(selected);
      const [detail, events] = await Promise.all([
        getJSON(base, controller.signal),
        getJSON(base + '/events', controller.signal),
      ]);
      if (token !== state.selectionToken || selected !== runsSelect.value || controller !== state.detailController) return;
      renderRunDetail(detail, events);
    } else {
      renderRunDetail(null, []);
    }
    await refreshJob();
    statusLine.textContent = runs.length + ' runs · updated ' + new Date().toLocaleTimeString();
  } catch (error) {
    if (error && error.name === 'AbortError') return;
    statusLine.textContent = 'Connection unavailable: ' + connectionError(error);
  } finally {
    state.polling = false;
  }
}

function newIdempotencyKey() {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID();
  }
  const bytes = new Uint8Array(16);
  if (typeof crypto !== 'undefined' && typeof crypto.getRandomValues === 'function') {
    crypto.getRandomValues(bytes);
    return Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('');
  }
  return Date.now().toString(16) + '-' + Math.random().toString(16).slice(2)
    + '-' + Math.random().toString(16).slice(2);
}

function launchErrorText(status) {
  switch (status) {
  case 400: return 'Launch rejected: check the benchmark and model selection.';
  case 403: return 'Launch rejected: use this dashboard session only (cross-origin or CSRF check failed).';
  case 409: return 'Launch rejected: that request key was already used for different settings.';
  case 413:
  case 415: return 'Launch rejected: invalid request format.';
  case 429: return 'Too many launches are active. Try again later.';
  case 503: return 'Launch unavailable: the server credential is missing or the service is shutting down.';
  default: return 'Launch failed (HTTP ' + status + ').';
  }
}

function setActiveJob(id) {
  state.activeJobID = id;
  state.jobActive = true;
  storeJobID(id);
}

async function launchBenchmark() {
  if (state.launchInFlight || !state.launchEnabled || !csrfMeta) return;
  const benchmarkID = selectedBenchmarkID();
  const model = effectiveModel();
  if (!benchmarkID || !model) {
    launchStatus.textContent = 'Select a benchmark and model first.';
    return;
  }
  const token = csrfMeta.getAttribute('content') || '';
  if (!token) {
    launchStatus.textContent = 'Launch is not enabled for this dashboard.';
    return;
  }
  state.launchInFlight = true;
  launchButton.disabled = true;
  launchStatus.textContent = 'Submitting launch…';
  try {
    const response = await fetch('/api/launch', {
      method: 'POST',
      credentials: 'same-origin',
      headers: {
        'Content-Type': 'application/json',
        'X-CSRF-Token': token,
        Accept: 'application/json',
      },
      body: JSON.stringify({
        benchmark_id: benchmarkID,
        model,
        idempotency_key: newIdempotencyKey(),
      }),
    });
    const data = await response.json().catch(() => null);
    if (response.status === 200 || response.status === 202) {
      const jobID = data ? safeText(data.job_id) : '';
      if (!validJobID(jobID)) throw new Error('invalid job ID');
      setActiveJob(jobID);
      launchStatus.textContent = (response.status === 200 ? 'Existing launch ' : 'Launch accepted ')
        + shortID(jobID) + ' · status ' + safeText(data.status);
      jobStatus.textContent = 'Polling job ' + shortID(jobID) + '…';
    } else {
      launchStatus.textContent = launchErrorText(response.status);
    }
  } catch (error) {
    launchStatus.textContent = 'Launch request failed. Retry from this dashboard.';
  } finally {
    state.launchInFlight = false;
    launchButton.disabled = false;
    void pollOnce();
  }
}

runsSelect.addEventListener('change', () => {
  state.selectedRunID = runsSelect.value;
  state.selectionToken++;
  if (state.detailController) state.detailController.abort();
  void pollOnce();
});
copyButton.addEventListener('click', () => { void copyRunID(); });
benchmarkSelect.addEventListener('change', () => {
  benchmarkIDInput.hidden = true;
  updatePreview();
});
benchmarkIDInput.addEventListener('input', updatePreview);
modelSelect.addEventListener('change', () => {
  updateCustomModel();
  updatePreview();
});
customModelInput.addEventListener('input', updatePreview);
launchButton.addEventListener('click', () => { void launchBenchmark(); });

launchSection.hidden = !state.launchEnabled;
updateCustomModel();
updatePreview();
void loadCatalog();
void pollOnce();
setInterval(() => { void pollOnce(); }, POLL_MS);