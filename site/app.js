/* ==========================================================================
   Klados — Interactive Mascot, Live Cluster Branch Simulator & Docs UX
   ========================================================================== */

(function () {
  'use strict';

  const prefersReducedMotion = window.matchMedia('(prefers-reduced-motion: reduce)').matches;

  /* ------------------------------------------------------------------------
     1. Interactive Mascot: subtle cursor eye tracking + joyful click wiggle
     ------------------------------------------------------------------------ */
  const mascot = document.getElementById('klados-mascot');
  const pupils = document.getElementById('klad-pupils');

  if (mascot && pupils && !prefersReducedMotion) {
    let rafId = null;
    let targetX = 0;
    let targetY = 0;
    let currentX = 0;
    let currentY = 0;

    function animateEyes() {
      currentX += (targetX - currentX) * 0.14;
      currentY += (targetY - currentY) * 0.14;
      pupils.setAttribute('transform', `translate(${currentX.toFixed(2)}, ${currentY.toFixed(2)})`);
      if (Math.abs(targetX - currentX) > 0.04 || Math.abs(targetY - currentY) > 0.04) {
        rafId = requestAnimationFrame(animateEyes);
      } else {
        rafId = null;
      }
    }

    window.addEventListener('pointermove', (e) => {
      const rect = mascot.getBoundingClientRect();
      const cx = rect.left + rect.width * 0.48;
      const cy = rect.top + rect.height * 0.43;
      const dx = e.clientX - cx;
      const dy = e.clientY - cy;
      const dist = Math.hypot(dx, dy) || 1;
      const maxOffset = 4.2;
      const scale = Math.min(dist / 260, 1);
      targetX = (dx / dist) * maxOffset * scale;
      targetY = (dy / dist) * maxOffset * scale;
      if (!rafId) rafId = requestAnimationFrame(animateEyes);
    }, { passive: true });

    mascot.addEventListener('click', () => {
      mascot.classList.remove('wiggle');
      void mascot.offsetWidth;
      mascot.classList.add('wiggle');
      setTimeout(() => mascot.classList.remove('wiggle'), 1200);
    });
  }

  /* ------------------------------------------------------------------------
     2. Copy buttons (Hero inline command + Terminals)
     ------------------------------------------------------------------------ */
  document.querySelectorAll('.copy-inline').forEach((btn) => {
    btn.addEventListener('click', async () => {
      const box = btn.closest('[data-copy-text]');
      const text = box ? box.getAttribute('data-copy-text') : '';
      if (!text) return;
      try {
        await navigator.clipboard.writeText(text);
        const orig = btn.textContent;
        btn.textContent = 'Copied!';
        setTimeout(() => { btn.textContent = orig; }, 1500);
      } catch {
        btn.textContent = 'Failed';
      }
    });
  });

  document.querySelectorAll('.copy-btn').forEach((btn) => {
    btn.addEventListener('click', async () => {
      const terminal = btn.closest('.terminal');
      if (!terminal) return;
      const activePanel = terminal.querySelector('.term-panel.active') || terminal;
      const pre = activePanel.querySelector('pre');
      if (!pre) return;
      const raw = activePanel.getAttribute('data-copy') || pre.textContent.trim().replace(/^\$\s+/gm, '');
      try {
        await navigator.clipboard.writeText(raw);
        const orig = btn.textContent;
        btn.textContent = 'Copied!';
        setTimeout(() => { btn.textContent = orig; }, 1600);
      } catch {
        btn.textContent = 'Copy failed';
      }
    });
  });

  /* ------------------------------------------------------------------------
     3. Terminal CLI / Agent JSON switcher
     ------------------------------------------------------------------------ */
  document.querySelectorAll('[data-term-tabs]').forEach((wrap) => {
    const tabs = wrap.querySelectorAll('.term-tab');
    const panels = wrap.querySelectorAll('.term-panel');
    tabs.forEach((tab) => {
      tab.addEventListener('click', () => {
        const key = tab.getAttribute('data-term');
        tabs.forEach((t) => t.classList.toggle('active', t === tab));
        panels.forEach((p) => p.classList.toggle('active', p.getAttribute('data-term-panel') === key));
      });
    });
  });

  /* ------------------------------------------------------------------------
     4. Live Interactive Cluster Branch Simulator
     ------------------------------------------------------------------------ */
  const simRoot = document.getElementById('branch-sim');
  if (simRoot) {
    const state = {
      swapped: { api: true, billing: true, worker: false },
      mode: 'preview', // 'preview' | 'baseline'
      pruned: false,
      animating: false
    };

    const TOTAL_SERVICES = 5; // api, billing, worker, auth, web
    const chips = simRoot.querySelectorAll('.svc-chip');
    const modeBtns = simRoot.querySelectorAll('.mode-btn');
    const sendBtn = document.getElementById('sim-send-btn');
    const pruneBtn = document.getElementById('sim-prune-btn');
    const traceOut = document.getElementById('sim-trace-output');
    const metricSwapped = document.getElementById('metric-swapped');
    const metricSaved = document.getElementById('metric-saved');
    const clientHdrLabel = document.getElementById('client-hdr-label');
    const packet = document.getElementById('sim-packet');

    const el = (id) => document.getElementById(id);

    function renderSim() {
      const activeCount = state.pruned
        ? 0
        : Object.values(state.swapped).filter(Boolean).length;
      const hasBranch = !state.pruned && activeCount > 0;

      // Update service chip aria states
      chips.forEach((chip) => {
        const svc = chip.getAttribute('data-svc');
        chip.setAttribute('aria-pressed', String(!state.pruned && !!state.swapped[svc]));
      });

      // Update mode buttons & client header label
      modeBtns.forEach((b) => {
        b.classList.toggle('active', b.getAttribute('data-mode') === state.mode);
      });
      clientHdrLabel.textContent = state.mode === 'preview' && hasBranch ? 'pr-42' : 'baseline';
      clientHdrLabel.setAttribute('fill', state.mode === 'preview' && hasBranch ? '#FF8E82' : '#98A3B6');

      // Show/hide preview branch zone & nodes
      const branchZone = el('sim-branch-zone');
      branchZone.style.opacity = hasBranch ? '1' : '0.18';

      el('node-api-prev').classList.toggle('pruned', !hasBranch || !state.swapped.api);
      el('node-billing-prev').classList.toggle('pruned', !hasBranch || !state.swapped.billing);
      el('node-worker-prev').classList.toggle('pruned', !hasBranch || !state.swapped.worker);
      el('node-db-prev').classList.toggle('pruned', !hasBranch);
      el('node-redis-prev').classList.toggle('pruned', !hasBranch);

      // Update wires visibility
      const isPrev = state.mode === 'preview' && hasBranch;
      const apiSwap = hasBranch && state.swapped.api;
      const billSwap = hasBranch && state.swapped.billing;
      const workerSwap = hasBranch && state.swapped.worker;

      el('wire-gw-api-prev').style.opacity = apiSwap ? (isPrev ? '1' : '0.3') : '0';
      el('wire-gw-api-base').style.opacity = (!isPrev || !apiSwap) ? '1' : '0.28';

      el('wire-api-bill-prev').style.opacity = (apiSwap && billSwap) ? (isPrev ? '1' : '0.28') : '0';
      el('wire-api-prev-bill-base').style.opacity = (apiSwap && !billSwap) ? (isPrev ? '0.95' : '0.2') : '0';
      el('wire-api-base-bill-prev').style.opacity = (!apiSwap && billSwap) ? (isPrev ? '0.95' : '0.2') : '0';
      el('wire-api-bill-base').style.opacity = (!isPrev || (!apiSwap && !billSwap)) ? '1' : '0.25';

      el('wire-bill-prev-auth').style.opacity = billSwap ? (isPrev ? '1' : '0.25') : '0';
      el('wire-bill-base-auth').style.opacity = (!isPrev || !billSwap) ? '1' : '0.28';
      el('wire-prev-state').style.opacity = (apiSwap || billSwap) ? (isPrev ? '1' : '0.25') : '0';
      el('wire-worker-redis').style.opacity = workerSwap ? '0.95' : '0';

      // Prune button label
      pruneBtn.textContent = state.pruned ? 'Restore PR #42' : 'Merge and prune';

      // Metrics
      const savedPct = Math.round(((TOTAL_SERVICES - activeCount) / TOTAL_SERVICES) * 100);
      metricSwapped.textContent = `${activeCount} / ${TOTAL_SERVICES} services`;
      metricSaved.textContent = hasBranch ? `${savedPct}%` : '100% (pruned)';

      // Live trace summary
      if (state.pruned) {
        traceOut.innerHTML =
          '<span class="trace-pill trace-pill-neutral">pr-42 pruned</span>' +
          '<span>Preview pods, database, and Redis removed.</span>';
      } else if (!hasBranch || state.mode === 'baseline') {
        traceOut.innerHTML =
          '<span class="trace-pill trace-pill-neutral">baseline cluster</span>' +
          '<span>Gateway → api → billing → auth → baseline-pg (untouched)</span>';
      } else {
        const hops = [];
        hops.push(apiSwap ? 'api-pr-42' : 'api (shared)');
        hops.push(billSwap ? 'billing-pr-42' : 'billing (shared)');
        hops.push('auth (shared)');
        hops.push('pg:prev_pr_42');
        traceOut.innerHTML =
          '<span class="trace-pill trace-pill-coral">baggage: klados-preview=pr-42</span>' +
          `<span>${hops.join(' → ')}</span>`;
      }
    }

    function flashNode(id, coral) {
      const node = el(id);
      if (!node) return;
      const cls = coral ? 'pulse-hit-coral' : 'pulse-hit';
      node.classList.add(cls);
      setTimeout(() => node.classList.remove(cls), 480);
    }

    function animatePacketAlong(points, isPreview) {
      if (prefersReducedMotion) {
        points.forEach((pt) => { if (pt.hit) flashNode(pt.hit, !isPreview); });
        return;
      }
      state.animating = true;
      packet.setAttribute('fill', isPreview ? '#2DD4A0' : '#94A3B8');
      packet.setAttribute('filter', isPreview ? 'url(#glow-jade)' : 'none');
      packet.setAttribute('opacity', '1');

      let seg = 0;
      let segStart = performance.now();
      const segDuration = 290;

      function step(now) {
        if (seg >= points.length - 1) {
          packet.setAttribute('opacity', '0');
          state.animating = false;
          return;
        }
        const t = Math.min((now - segStart) / segDuration, 1);
        const eased = t < 0.5 ? 2 * t * t : 1 - Math.pow(-2 * t + 2, 2) / 2;
        const a = points[seg];
        const b = points[seg + 1];
        const x = a.x + (b.x - a.x) * eased;
        const y = a.y + (b.y - a.y) * eased;
        packet.setAttribute('cx', x.toFixed(1));
        packet.setAttribute('cy', y.toFixed(1));

        if (t >= 1) {
          if (b.hit) flashNode(b.hit, b.coral);
          seg += 1;
          segStart = now;
        }
        requestAnimationFrame(step);
      }

      if (points[0].hit) flashNode(points[0].hit, isPreview);
      requestAnimationFrame(step);
    }

    function fireRequest() {
      if (state.animating) return;
      const activeCount = state.pruned ? 0 : Object.values(state.swapped).filter(Boolean).length;
      const isPrev = state.mode === 'preview' && activeCount > 0;
      const apiSwap = isPrev && state.swapped.api;
      const billSwap = isPrev && state.swapped.billing;

      const path = [
        { x: 68, y: 156, hit: 'node-client', coral: isPrev },
        { x: 207, y: 156, hit: 'node-gw' },
        apiSwap
          ? { x: 370, y: 242, hit: 'node-api-prev' }
          : { x: 370, y: 90, hit: 'node-api-base' },
        billSwap
          ? { x: 547, y: 242, hit: 'node-billing-prev' }
          : { x: 547, y: 90, hit: 'node-billing-base' },
        { x: 717, y: 90, hit: 'node-auth-base', coral: isPrev },
        isPrev && (apiSwap || billSwap)
          ? { x: 880, y: 226, hit: 'node-db-prev' }
          : { x: 880, y: 90, hit: 'node-db-base' }
      ];

      animatePacketAlong(path, isPrev);
    }

    chips.forEach((chip) => {
      chip.addEventListener('click', () => {
        const svc = chip.getAttribute('data-svc');
        if (state.pruned) {
          state.pruned = false;
          state.swapped = { api: false, billing: false, worker: false };
          state.swapped[svc] = true;
        } else {
          state.swapped[svc] = !state.swapped[svc];
        }
        renderSim();
      });
    });

    modeBtns.forEach((btn) => {
      btn.addEventListener('click', () => {
        state.mode = btn.getAttribute('data-mode');
        renderSim();
        fireRequest();
      });
    });

    sendBtn.addEventListener('click', fireRequest);

    pruneBtn.addEventListener('click', () => {
      state.pruned = !state.pruned;
      if (!state.pruned && !Object.values(state.swapped).some(Boolean)) {
        state.swapped = { api: true, billing: true, worker: false };
      }
      renderSim();
    });

    renderSim();

    // Gentle auto-demonstration once simulator scrolls into view
    if ('IntersectionObserver' in window && !prefersReducedMotion) {
      let playedOnce = false;
      const obs = new IntersectionObserver((entries) => {
        if (entries[0].isIntersecting && !playedOnce) {
          playedOnce = true;
          setTimeout(fireRequest, 500);
          obs.disconnect();
        }
      }, { threshold: 0.45 });
      obs.observe(simRoot);
    }
  }

  /* ------------------------------------------------------------------------
     5. Multi-page Docs: Cross-page search, On-page TOC, and mobile sidebar
     ------------------------------------------------------------------------ */
  const DOCS_INDEX = [
    { title: 'Overview & installation', page: 'Getting started', href: 'index.html', keywords: 'install kubectl helm cli quickstart overview first preview' },
    { title: 'Install klados-operator', page: 'Getting started', href: 'index.html#install', keywords: 'kubectl apply install.yaml helm oci ghcr klados-system crds' },
    { title: 'Install the klados CLI', page: 'Getting started', href: 'index.html#install-cli', keywords: 'install.sh curl macos linux binary --operator' },
    { title: 'Quickstart: first preview', page: 'Getting started', href: 'index.html#quickstart', keywords: 'klados up swap wait json down lifecycle' },
    { title: 'Set up previews with Helm', page: 'Getting started · Set up with Helm', href: 'previews-chart.html', keywords: 'klados-previews helm chart values profiles policy postgres extraObjects' },
    { title: 'One PostgreSQL server for all previews', page: 'Getting started · Set up with Helm', href: 'previews-chart.html#one-postgresql-server-for-all-previews', keywords: 'klados-previews postgres enabled file_copy_method clone max_connections superuser' },
    { title: 'HTTPRoutes, ServiceProfiles, and Policies', page: 'Architecture & routing', href: 'architecture.html#routing-profiles', keywords: 'httproute baggage requestheadermodifier sibling routes extraHttpRouteRefs serviceprofile kladospolicy kladosclusterpolicy cel validatingadmissionpolicy hooks' },
    { title: 'GAMMA service mesh and W3C baggage', page: 'Architecture & routing', href: 'architecture.html#mesh-requirements', keywords: 'gamma istio cilium linkerd httproute meshRouting meshPorts baggage rewriteServiceUrls east-west' },
    { title: 'Why databases and caches use env injection', page: 'Architecture & routing', href: 'architecture.html#db-redis-why', keywords: 'database_url redis_url wire protocol tcp connection pool bullmq background worker' },
    { title: 'Safety, background sweeps & RBAC', page: 'Architecture & routing', href: 'architecture.html#safety', keywords: 'cloneable unsafe-to-clone background sweepers cronjob rbac same-namespace' },
    { title: 'Comparison: mirrord, Signadot, vCluster & Telepresence', page: 'Getting started · Comparison', href: 'comparison.html', keywords: 'comparison alternatives vs mirrord signadot vcluster telepresence matrix license' },
    { title: 'Klados vs. mirrord', page: 'Getting started · Comparison', href: 'comparison.html#vs-mirrord', keywords: 'mirrord metalbear preview environments db_branches queue splitting mirrord-agent ld_preload sip license' },
    { title: 'Klados vs. Signadot', page: 'Getting started · Comparison', href: 'comparison.html#vs-signadot', keywords: 'signadot sandboxes devmesh routegroups routes api resource plugins saas local connect' },
    { title: 'Klados vs. vCluster', page: 'Getting started · Comparison', href: 'comparison.html#vs-vcluster', keywords: 'vcluster loft virtual cluster fromHost sleep mode crd operator helm' },
    { title: 'Klados vs. Telepresence', page: 'Getting started · Comparison', href: 'comparison.html#vs-telepresence', keywords: 'telepresence cncf ambassador traffic agent intercept wiretap replace docker root daemon tun' },
    { title: 'Resources overview', page: 'Resources', href: 'stateful-services.html', keywords: 'resources databases caches queues storage secrets resourceclass params env outputs' },
    { title: 'Resource classes that Klados ships', page: 'Resources', href: 'stateful-services.html#classes-that-klados-ships', keywords: 'postgres redis mysql mongodb minio kafka redpanda opensearch vault openbao classes.yaml' },
    { title: 'Write a ResourceClass', page: 'Resources', href: 'stateful-services.html#write-a-class', keywords: 'resourceclass custom tool rabbitmq create delete job outputs secrets objects' },
    { title: 'ResourceClass fields', page: 'Resources', href: 'stateful-services.html#fields', keywords: 'params locked secrets certificate prepare networkPolicy allowedNamespaces database' },
    { title: 'Placeholder reference', page: 'Resources', href: 'stateful-services.html#placeholders', keywords: 'placeholders template PreviewName Param Secret JobOutput Resource urlquery HookOutput' },
    { title: 'Share a result between previews (prepare)', page: 'Resources', href: 'stateful-services.html#share-a-result-between-previews', keywords: 'prepare maxAge key job template shared resourceclass' },
    { title: 'Use another operator', page: 'Resources', href: 'stateful-services.html#use-another-operator', keywords: 'ready-condition operator crd rbac extraRules' },
    { title: 'Copy a StatefulSet, Deployment, or Cluster', page: 'Resources', href: 'stateful-services.html#copy-what-already-runs', keywords: 'from data snapshot empty volumesnapshot statefulset' },
    { title: 'PostgreSQL', page: 'Resources · PostgreSQL', href: 'postgres.html', keywords: 'postgres postgresql database rds cloudnativepg cnpg' },
    { title: 'Copy PostgreSQL with pg_dump', page: 'Resources · PostgreSQL', href: 'postgres.html#a-copy-with-pg_dump-postgres-copy', keywords: 'postgres-copy schema data seed migration prisma drizzle' },
    { title: 'Branch a PostgreSQL template database', page: 'Resources · PostgreSQL', href: 'postgres.html#a-branch-of-a-template-database-postgres-branch', keywords: 'postgres-branch file_copy_method clone xfs btrfs zfs template templateMaxAge prepare timescaledb' },
    { title: 'Copy a CloudNativePG cluster', page: 'Resources · PostgreSQL', href: 'postgres.html#copy-a-cloudnativepg-cluster', keywords: 'snapshot volumesnapshot csi latestSnapshot walSnapshot' },
    { title: 'The baseline database (postgres-shared)', page: 'Resources · PostgreSQL', href: 'postgres.html#the-baseline-database-postgres-shared', keywords: 'postgres-shared shared baseline database' },
    { title: 'Redis per preview', page: 'Resources · Redis', href: 'redis.html#a-redis-per-preview-redis', keywords: 'redis bullmq streams pubsub maxmemory noeviction networkPolicy' },
    { title: 'Database on a shared Redis', page: 'Resources · Redis', href: 'redis.html#a-database-on-a-shared-redis-redis-shared-db', keywords: 'redis-shared-db logical database select lease flushdb cluster' },
    { title: 'Vault or OpenBao per preview', page: 'Resources · Vault & OpenBao', href: 'vault.html#a-vault-or-openbao-per-preview', keywords: 'vault openbao hashicorp kv transit pki' },
    { title: 'OpenBao self-initialization', page: 'Resources · Vault & OpenBao', href: 'vault.html#let-openbao-set-itself-up', keywords: 'openbao self-init initialize hcl database engine postgres' },
    { title: 'External Secrets Operator', page: 'Resources · Vault & OpenBao', href: 'vault.html#external-secrets-operator', keywords: 'eso externalsecret secretstore clustersecretstore copy' },
    { title: 'secretOverrides', page: 'Resources · Vault & OpenBao', href: 'vault.html#change-a-few-keys-secretoverrides', keywords: 'secretOverrides secret keys rewire baseline' },
    { title: 'MinIO per preview', page: 'Resources · MinIO & S3', href: 'minio.html#a-minio-per-preview', keywords: 'minio s3 object storage buckets' },
    { title: 'Bucket per preview on shared storage', page: 'Resources · MinIO & S3', href: 'minio.html#a-bucket-per-preview-on-shared-storage', keywords: 'shared minio aws s3 r2 bucket' },
    { title: 'Clone a StatefulSet as a service', page: 'Resources · StatefulSets', href: 'statefulsets.html#clone-a-statefulset-as-a-service', keywords: 'statefulset workloadKind headless volumeClaimTemplates' },
    { title: 'Copy a StatefulSet as a resource', page: 'Resources · StatefulSets', href: 'statefulsets.html#copy-a-statefulset-as-a-resource', keywords: 'statefulset from data snapshot replicas egress' },
    { title: 'Volume isolation modes', page: 'Resources · StatefulSets', href: 'statefulsets.html#volume-isolation-modes-volumeoverrides', keywords: 'volumeOverrides ephemeralPVC sharedName data copy subPath emptyDir' },
    { title: 'Your own variable names', page: 'Zero-code integration', href: 'zero-code.html#custom-env', keywords: 'env custom database redis variables DB_HOST DATABASE_URL init containers migrations' },
    { title: 'W3C baggage & OpenTelemetry propagation', page: 'Zero-code integration', href: 'zero-code.html#header-propagation', keywords: 'opentelemetry otel_propagators tracecontext baggage auto-instrumentation' },
    { title: 'Node.js NODE_OPTIONS preload script', page: 'Zero-code integration', href: 'zero-code.html#node-preload', keywords: 'asynclocalstorage propagate.cjs node_options configmap http' },
    { title: 'Helm chart & manifest diffs', page: 'Core concepts · Helm & manifest diffs', href: 'helm-and-manifests.html', keywords: 'helm chart manifest diff podSpecPatch createIfMissing httpRouteOverrides kustomize yaml klados diff' },
    { title: 'klados diff & up Helm flags', page: 'Core concepts · Helm & manifest diffs', href: 'helm-and-manifests.html#cli-workflow', keywords: 'klados diff --helm-chart --helm-base-ref --manifests --base-manifests --on-unsupported-diff' },
    { title: 'Control what a diff adds', page: 'Core concepts · Helm & manifest diffs', href: 'helm-and-manifests.html#control-diff', keywords: 'exclude-workload ignore-configmap max-diff-workloads jobs-as-hooks migration job' },
    { title: 'Manifest override security & KladosPolicy', page: 'Core concepts · Helm & manifest diffs', href: 'helm-and-manifests.html#security', keywords: 'blockManifestOverrides blockNewWorkloads newWorkloadProfile securityContext serviceAccountName hostPath pvc' },
    { title: 'Local hot-reload development (klados dev)', page: 'Core concepts · Local hot-reload', href: 'local-dev.html', keywords: 'local dev hot reload klados dev tunnel sync yamux port-forward klados-tunnel monorepo' },
    { title: 'Monorepo klados.yaml & multi-service dev', page: 'Core concepts · Local hot-reload', href: 'local-dev.html#klados-yaml', keywords: 'klados.yaml monorepo mixed workload web api worker sync air vite nextjs ide env-file' },
    { title: 'Multi-developer concurrency & dev security policies', page: 'Core concepts · Local hot-reload', href: 'local-dev.html#multi-dev', keywords: 'multi developer shared cluster conflict allowDevMode blockDevSyncMode blockDevFileExport redactDevEnvKeys' },
    { title: 'CI/CD overview & RBAC setup', page: 'CI/CD', href: 'ci.html', keywords: 'ci cd pipeline automation kubeconfig klados-agent role clusterrole serviceaccount' },
    { title: 'Least-privilege klados-agent RBAC', page: 'CI/CD', href: 'ci.html#rbac', keywords: 'serviceaccount role clusterrole rolebinding kubeconfig preview_kubeconfig secret token' },
    { title: 'CI policy guardrails', page: 'CI/CD', href: 'ci.html#guardrails', keywords: 'kladospolicy allowedImageRegistries maxPreviewsPerNamespace maxTtl requireServiceProfile' },
    { title: 'Structured JSON output for CI', page: 'CI/CD', href: 'ci.html#json-output', keywords: 'json jq previewUrl routingHeader curlExample resources' },
    { title: 'GitHub Actions integration', page: 'CI/CD · GitHub Actions', href: 'ci-github.html', keywords: 'github actions workflow pull_request ghcr comment environment teardown' },
    { title: 'GitHub Actions complete PR workflow', page: 'CI/CD · GitHub Actions', href: 'ci-github.html#workflow', keywords: 'pull_request opened synchronize closed deploy-preview teardown-preview sticky comment' },
    { title: 'GitHub Actions container image & security', page: 'CI/CD · GitHub Actions', href: 'ci-github.html#pr-comment', keywords: 'github-script updateComment environment url concurrency fork pull_request_target' },
    { title: 'GitLab CI integration', page: 'CI/CD · GitLab CI', href: 'ci-gitlab.html', keywords: 'gitlab ci merge_request_event environments on_stop auto_stop_in dotenv' },
    { title: 'GitLab CI complete MR pipeline', page: 'CI/CD · GitLab CI', href: 'ci-gitlab.html#pipeline', keywords: 'gitlab-ci.yml docker build push deploy_preview stop_preview gateway' },
    { title: 'GitLab Dynamic Environments & auto teardown', page: 'CI/CD · GitLab CI', href: 'ci-gitlab.html#environments', keywords: 'dotenv preview_url on_stop auto_stop_in allow_failure git_strategy none' },
    { title: 'Monorepo previews overview', page: 'Monorepo', href: 'monorepo.html', keywords: 'monorepo multi-service swap affected changed apps serviceprofile' },
    { title: 'Monorepo path filtering (GitHub Actions)', page: 'Monorepo', href: 'monorepo.html#path-filter', keywords: 'paths-filter dorny multi-service swap github actions' },
    { title: 'Nx monorepo integration', page: 'Monorepo · Nx', href: 'monorepo-nx.html', keywords: 'nx monorepo affected projects show app_deployments_map' },
    { title: 'Nx GitLab CI drop-in template', page: 'Monorepo · Nx', href: 'monorepo-nx.html#gitlab-template', keywords: 'gitlab-ci.preview.yml nx show projects affected app_deployments_map include' },
    { title: 'Nx with GitHub Actions', page: 'Monorepo · Nx', href: 'monorepo-nx.html#github-nx', keywords: 'nx github actions affected fetch-depth swap' },
    { title: 'Runtimes & CRDs overview', page: 'Runtimes & CRDs', href: 'runtimes.html', keywords: 'runtimes crds operators control plane hooks configMapOverrides fqdn baseline image inheritance' },
    { title: 'Cross-namespace runtime checklist', page: 'Runtimes & CRDs', href: 'runtimes.html#cross-namespace', keywords: 'cross-namespace fqdn svc.cluster.local networkpolicy callbacks' },
    { title: 'Agent Substrate integration', page: 'Runtimes & CRDs · Agent Substrate', href: 'agent-substrate.html', keywords: 'agent substrate actor actortemplate atespace in-cluster routing hooks serviceprofile' },
    { title: 'Agent Substrate three-leg routing model', page: 'Runtimes & CRDs · Agent Substrate', href: 'agent-substrate.html#routing-model', keywords: 'agent substrate routing baggage fqdn callbacks rewriteServiceUrls' },
    { title: 'Agent Substrate egress backend router', page: 'Runtimes & CRDs · Agent Substrate', href: 'agent-substrate.html#egress-backend', keywords: 'klados-substrate-router substrateRouter spiffe egress gateway maxConnectionAge' },
    { title: 'Actor & ActorTemplate-only PRs (baseline image)', page: 'Runtimes & CRDs · Agent Substrate', href: 'agent-substrate.html#actor-only-prs', keywords: 'actor actortemplate baseline image inheritance swap without image' },
    { title: 'PreviewEnvironment CRD reference', page: 'Reference', href: 'reference.html#previewenvironment', keywords: 'crd previewenvironment prev baseNamespace services routing resources hooks ttl failFast pinBaseline' },
    { title: 'ServiceProfile CRD reference', page: 'Reference', href: 'reference.html#serviceprofile', keywords: 'serviceprofile sp lockOverrides volumeOverrides configMapOverrides secretOverrides preProvision postReady postTeardown' },
    { title: 'Edit a baseline value', page: 'Reference', href: 'reference.html#edit-baseline-value', keywords: 'baseline replace regexReplace jq envOverrides configMapOverrides secretOverrides' },
    { title: 'ResourceClass CRD reference', page: 'Reference', href: 'reference.html#resourceclass', keywords: 'resourceclass cluster-scoped prepare' },
    { title: 'KladosPolicy & KladosClusterPolicy reference', page: 'Reference', href: 'reference.html#kladospolicy', keywords: 'kladospolicy kpol kcpol requireServiceProfile blockCustomHooks blockCallerSecretRefs allowedResources blockCustomResources newWorkloadProfile' },
    { title: 'klados CLI reference', page: 'Reference', href: 'reference.html#cli', keywords: 'klados up dev diff dry-run status renew list logs down version swap pin-baseline on-refused-service flags' }
  ];

  const searchInput = document.getElementById('docs-search');
  const searchResults = document.getElementById('docs-search-results');

  if (searchInput && searchResults) {
    function renderSearchResults(query) {
      const q = query.trim().toLowerCase();
      if (!q) {
        searchResults.classList.remove('open');
        searchResults.innerHTML = '';
        return;
      }
      const tokens = q.split(/\s+/).filter(Boolean);
      const matches = DOCS_INDEX.filter((item) => {
        const haystack = `${item.title} ${item.page} ${item.keywords}`.toLowerCase();
        return tokens.every((t) => haystack.includes(t));
      }).slice(0, 8);

      if (matches.length === 0) {
        searchResults.innerHTML = '<div class="docs-search-empty">No matching docs found.</div>';
      } else {
        searchResults.innerHTML = matches
          .map(
            (m) =>
              `<a class="docs-search-item" href="${m.href}">` +
              `<span class="docs-search-item-title">${m.title}</span>` +
              `<span class="docs-search-item-meta">${m.page}</span>` +
              `</a>`
          )
          .join('');
      }
      searchResults.classList.add('open');
    }

    searchInput.addEventListener('input', () => renderSearchResults(searchInput.value));
    searchInput.addEventListener('focus', () => {
      if (searchInput.value.trim()) renderSearchResults(searchInput.value);
    });

    document.addEventListener('click', (e) => {
      if (!e.target.closest('.docs-search-wrap')) {
        searchResults.classList.remove('open');
      }
    });

    document.addEventListener('keydown', (e) => {
      if (e.key === '/' && document.activeElement !== searchInput && !/INPUT|TEXTAREA/.test(document.activeElement.tagName)) {
        e.preventDefault();
        searchInput.focus();
      } else if (e.key === 'Escape' && document.activeElement === searchInput) {
        searchResults.classList.remove('open');
        searchInput.blur();
      }
    });
  }

  // Mobile sidebar toggle
  const sidebarToggle = document.getElementById('docs-sidebar-toggle');
  const sidebarNav = document.getElementById('docs-sidebar-nav');
  if (sidebarToggle && sidebarNav) {
    sidebarToggle.addEventListener('click', () => {
      const open = sidebarNav.classList.toggle('open');
      sidebarToggle.setAttribute('aria-expanded', String(open));
    });
  }

  // On-page Table of Contents scroll spy
  const tocLinks = Array.from(document.querySelectorAll('.docs-toc-link'));
  const docSections = Array.from(document.querySelectorAll('.docs-section[id]'));
  if (tocLinks.length > 0 && docSections.length > 0 && 'IntersectionObserver' in window) {
    const tocObserver = new IntersectionObserver(
      (entries) => {
        entries.forEach((entry) => {
          if (entry.isIntersecting) {
            const id = entry.target.getAttribute('id');
            tocLinks.forEach((l) => l.classList.toggle('active', l.getAttribute('href') === '#' + id));
          }
        });
      },
      { rootMargin: '-18% 0px -70% 0px' }
    );
    docSections.forEach((s) => tocObserver.observe(s));
  }
})();
