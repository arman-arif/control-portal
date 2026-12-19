export class ApiError extends Error {
  constructor(status, message) {
    super(message)
    this.status = status
  }
}

async function request(method, path, body) {
  const res = await fetch(path, {
    method,
    credentials: 'same-origin',
    headers: {
      'Content-Type': 'application/json',
      // Required by the panel on every state-changing call (CSRF guard).
      'X-Keel-Request': '1',
    },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (res.status === 204) return null
  const data = await res.json().catch(() => null)
  if (!res.ok) {
    // The session expired or was revoked: send the user back to the login screen.
    if (res.status === 401 && !path.startsWith('/api/auth/')) {
      window.dispatchEvent(new Event('keel:logged-out'))
    }
    throw new ApiError(res.status, data?.error || `Request failed (${res.status})`)
  }
  return data
}

// filesURL builds a file manager URL: query picks the scope (site_id=… or
// root=1), path the file or folder (the top of the scope when empty).
function filesURL(serverId, suffix, query, path) {
  return `/api/servers/${serverId}/files${suffix}?${query}${path ? `&path=${encodeURIComponent(path)}` : ''}`
}

// uploadFile sends a file as the request body. It uses XMLHttpRequest,
// which reports upload progress (fetch does not).
function uploadFile(serverId, query, path, file, overwrite, onProgress) {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open('POST', filesURL(serverId, '/upload', query, path) + (overwrite ? '&overwrite=1' : ''))
    xhr.setRequestHeader('X-Keel-Request', '1')
    xhr.upload.onprogress = (e) => onProgress?.(e.loaded)
    xhr.onload = () => {
      if (xhr.status === 204) return resolve(null)
      let message = `Upload failed (${xhr.status})`
      try {
        message = JSON.parse(xhr.responseText).error || message
      } catch {
        // not JSON
      }
      if (xhr.status === 401) window.dispatchEvent(new Event('keel:logged-out'))
      reject(new ApiError(xhr.status, message))
    }
    xhr.onerror = () => reject(new ApiError(0, 'The upload failed; check the connection'))
    xhr.send(file)
  })
}

export const api = {
  authStatus: () => request('GET', '/api/auth/status'),
  me: () => request('GET', '/api/auth/me'),
  signup: (email, password) => request('POST', '/api/auth/signup', { email, password }),
  login: (email, password) => request('POST', '/api/auth/login', { email, password }),
  logout: () => request('POST', '/api/auth/logout'),
  secondFactor: (method, code, credential) => request('POST', '/api/auth/2fa', { method, code, credential }),
  beginPasskeyLogin: () => request('POST', '/api/auth/2fa/passkey'),
  beginPasskey: (password) => request('POST', '/api/account/2fa/passkeys', { password }),
  finishPasskey: (name, credential) => request('POST', '/api/account/2fa/passkeys/finish', { name, credential }),
  renamePasskey: (id, name) => request('PATCH', `/api/account/2fa/passkeys/${id}`, { name }),
  deletePasskey: (id, password) => request('DELETE', `/api/account/2fa/passkeys/${id}`, { password }),
  sendLoginEmail: () => request('POST', '/api/auth/2fa/email'),
  team: () => request('GET', '/api/team'),
  setTeamSettings: (settings) => request('PUT', '/api/team/settings', settings),
  createInvite: (email, role, serverIds) => request('POST', '/api/team/invites', { email, role, server_ids: serverIds }),
  setMemberServers: (id, serverIds) => request('PATCH', `/api/team/members/${id}`, { server_ids: serverIds }),
  deleteInvite: (id) => request('DELETE', `/api/team/invites/${id}`),
  setMemberRole: (id, role) => request('PATCH', `/api/team/members/${id}`, { role }),
  removeMember: (id) => request('DELETE', `/api/team/members/${id}`),
  invite: (token) => request('GET', `/api/invites?token=${encodeURIComponent(token)}`),
  acceptInvite: (token, password) => request('POST', '/api/invites/accept', { token, password }),
  setupEmail2FA: (password) => request('POST', '/api/account/2fa/email', { password }),
  confirmEmail2FA: (code) => request('POST', '/api/account/2fa/email/confirm', { code }),
  disableEmail2FA: (password) => request('POST', '/api/account/2fa/email/disable', { password }),
  twoFactor: () => request('GET', '/api/account/2fa'),
  setupTOTP: (password) => request('POST', '/api/account/2fa/totp', { password }),
  confirmTOTP: (code) => request('POST', '/api/account/2fa/totp/confirm', { code }),
  disableTOTP: (password) => request('POST', '/api/account/2fa/totp/disable', { password }),
  newRecoveryCodes: (password) => request('POST', '/api/account/2fa/recovery', { password }),

  audit: ({ actor = '', before = 0 } = {}) =>
    request('GET', `/api/audit?${actor ? `actor=${actor}&` : ''}${before ? `before=${before}` : ''}`),

  servers: () => request('GET', '/api/servers'),
  server: (id) => request('GET', `/api/servers/${id}`),
  createServer: (name, cloud) => request('POST', '/api/servers', cloud ? { name, cloud } : { name }),
  deleteServer: (id, destroy) => request('DELETE', `/api/servers/${id}${destroy ? '?destroy=true' : ''}`),
  cloudAccounts: () => request('GET', '/api/cloud-accounts'),
  createCloudAccount: (provider, name, credentials) => request('POST', '/api/cloud-accounts', { provider, name, credentials }),
  deleteCloudAccount: (id) => request('DELETE', `/api/cloud-accounts/${id}`),
  cloudOptions: (id) => request('GET', `/api/cloud-accounts/${id}/options`),
  serverCloud: (id) => request('GET', `/api/servers/${id}/cloud`),
  installCommand: (id) => request('POST', `/api/servers/${id}/install-command`),
  stats: (id) => request('GET', `/api/servers/${id}/stats`),
  serviceAction: (id, name, action) =>
    request('POST', `/api/servers/${id}/services/${encodeURIComponent(name)}/${action}`),
  refreshPackages: (id) => request('POST', `/api/servers/${id}/packages/refresh`),
  stackInstall: (id, component, version) =>
    request('POST', `/api/servers/${id}/stack/install`, version ? { component, version } : { component }),
  jobs: (id) => request('GET', `/api/servers/${id}/jobs`),
  setRootTools: (id, enabled, confirm) => request('PUT', `/api/servers/${id}/root-tools`, { enabled, confirm }),
  workers: (siteId) => request('GET', `/api/sites/${siteId}/workers`),
  createWorker: (siteId, worker) => request('POST', `/api/sites/${siteId}/workers`, worker),
  updateWorker: (id, worker) => request('PUT', `/api/workers/${id}`, worker),
  deleteWorker: (id) => request('DELETE', `/api/workers/${id}`),
  restartWorker: (id) => request('POST', `/api/workers/${id}/restart`),
  workerLog: (id, process) => request('GET', `/api/workers/${id}/log?process=${process}`),
  cronJobs: (serverId) => request('GET', `/api/servers/${serverId}/cron`),
  createCronJob: (serverId, job) => request('POST', `/api/servers/${serverId}/cron`, job),
  updateCronJob: (id, job) => request('PUT', `/api/cron/${id}`, job),
  deleteCronJob: (id) => request('DELETE', `/api/cron/${id}`),
  runCronJob: (id) => request('POST', `/api/cron/${id}/run`),
  firewall: (serverId) => request('GET', `/api/servers/${serverId}/firewall`),
  changeFirewall: (serverId, change) => request('POST', `/api/servers/${serverId}/firewall`, change),
  installFirewall: (serverId) => request('POST', `/api/servers/${serverId}/firewall/install`),
  dbTables: (id) => request('GET', `/api/databases/${id}/tables`),
  dbRows: (id, table, { offset = 0, order = '', desc = false } = {}) =>
    request(
      'GET',
      `/api/databases/${id}/tables/${encodeURIComponent(table)}/rows?offset=${offset}${order ? `&order=${encodeURIComponent(order)}${desc ? '&desc=1' : ''}` : ''}`,
    ),
  dbChangeRow: (id, table, change) => request('POST', `/api/databases/${id}/tables/${encodeURIComponent(table)}/rows`, change),
  dbRunSQL: (id, sql) => request('POST', `/api/databases/${id}/sql`, { sql }),
  listFiles: (serverId, query, path) => request('GET', filesURL(serverId, '', query, path)),
  readFile: (serverId, query, path) => request('GET', filesURL(serverId, '/content', query, path)),
  saveFile: (serverId, query, path, content, create) =>
    request('PUT', filesURL(serverId, '/content', query, path), { content, create }),
  fileOp: (serverId, query, op) => request('POST', filesURL(serverId, '/op', query), op),
  downloadURL: (serverId, query, path) => filesURL(serverId, '/download', query, path),
  uploadFile,
  serverUsers: (serverId) => request('GET', `/api/servers/${serverId}/system-users`),
  createServerUser: (serverId, name, sudo) => request('POST', `/api/servers/${serverId}/system-users`, { name, sudo }),
  deleteServerUser: (serverId, name) => request('DELETE', `/api/servers/${serverId}/system-users/${name}`),
  setServerUserSudo: (serverId, name, sudo) => request('PUT', `/api/servers/${serverId}/system-users/${name}/sudo`, { sudo }),
  addSSHKey: (serverId, name, key) => request('POST', `/api/servers/${serverId}/system-users/${name}/keys`, { key }),
  removeSSHKey: (serverId, name, fingerprint) =>
    request('DELETE', `/api/servers/${serverId}/system-users/${name}/keys?fingerprint=${encodeURIComponent(fingerprint)}`),
  sites: (serverId) => request('GET', `/api/servers/${serverId}/sites`),
  createSite: (serverId, site) => request('POST', `/api/servers/${serverId}/sites`, site),
  site: (id) => request('GET', `/api/sites/${id}`),
  updateSite: (id, changes) => request('PATCH', `/api/sites/${id}`, changes),
  databases: (serverId) => request('GET', `/api/servers/${serverId}/databases`),
  createDatabase: (serverId, name, createUser) => request('POST', `/api/servers/${serverId}/databases`, { name, create_user: createUser }),
  deleteDatabase: (id) => request('DELETE', `/api/databases/${id}`),
  createDBUser: (serverId, name, databaseIds) =>
    request('POST', `/api/servers/${serverId}/database-users`, { name, database_ids: databaseIds }),
  setDBUserDatabases: (id, databaseIds) => request('PUT', `/api/database-users/${id}/databases`, { database_ids: databaseIds }),
  dbUserPassword: (id) => request('GET', `/api/database-users/${id}/password`),
  resetDBUserPassword: (id) => request('POST', `/api/database-users/${id}/password`),
  deleteDBUser: (id) => request('DELETE', `/api/database-users/${id}`),

  serverBackups: (serverId) => request('GET', `/api/servers/${serverId}/backups`),
  siteBackups: (siteId) => request('GET', `/api/sites/${siteId}/backups`),
  setSiteBackupDatabases: (siteId, databaseIds) => request('PUT', `/api/sites/${siteId}/backup-databases`, { database_ids: databaseIds }),
  createSiteBackup: (siteId, destinationId) => request('POST', `/api/sites/${siteId}/backups`, { destination_id: destinationId ?? null }),
  databaseBackups: (databaseId) => request('GET', `/api/databases/${databaseId}/backups`),
  createDatabaseBackup: (databaseId, destinationId) => request('POST', `/api/databases/${databaseId}/backups`, { destination_id: destinationId ?? null }),
  deleteBackup: (id) => request('DELETE', `/api/backups/${id}`),
  smtp: () => request('GET', '/api/smtp'),
  saveSMTP: (body) => request('PUT', '/api/smtp', body),
  testSMTP: (body) => request('POST', '/api/smtp/test', body),
  deleteSMTP: () => request('DELETE', '/api/smtp'),
  destinations: () => request('GET', '/api/storage-destinations'),
  createDestination: (body) => request('POST', '/api/storage-destinations', body),
  testDestination: (body) => request('POST', '/api/storage-destinations/test', body),
  deleteDestination: (id) => request('DELETE', `/api/storage-destinations/${id}`),
  destinationBackups: (id) => request('GET', `/api/storage-destinations/${id}/backups`),
  backupSchedule: (kind, id) => request('GET', `/api/${kind}/${id}/backup-schedule`),
  setBackupSchedule: (kind, id, body) => request('PUT', `/api/${kind}/${id}/backup-schedule`, body),
  stagingSites: (siteId) => request('GET', `/api/sites/${siteId}/staging`),
  createStaging: (siteId, domain) => request('POST', `/api/sites/${siteId}/staging`, { domain }),
  pushStaging: (siteId, body) => request('POST', `/api/sites/${siteId}/push`, body),
  restoreBackup: (id, body) => request('POST', `/api/backups/${id}/restore`, body),
  setRepository: (id, repoUrl, branch, installationId, hostKeys) =>
    request('PUT', `/api/sites/${id}/repository`, {
      repo_url: repoUrl,
      branch,
      installation_id: installationId ?? null,
      host_keys: hostKeys ?? [],
    }),
  gitHosts: () => request('GET', '/api/git-hosts'),
  saveGitApp: (provider, clientId, clientSecret) =>
    request('PUT', `/api/git-hosts/${provider}`, { client_id: clientId, client_secret: clientSecret }),
  deleteGitHost: (provider) => request('DELETE', `/api/git-hosts/${provider}`),
  connectGitHost: (provider) => request('POST', `/api/git-hosts/${provider}/connect`),
  gitHostRepos: (provider, search) => request('GET', `/api/git-hosts/${provider}/repositories?search=${encodeURIComponent(search ?? '')}`),
  connectRepository: (id) => request('POST', `/api/sites/${id}/repository/connect`),
  scanHostKeys: (id, repoUrl) => request('POST', `/api/sites/${id}/repository/host-keys`, { repo_url: repoUrl }),
  githubApp: () => request('GET', '/api/github-app'),
  githubAppManifest: (organization) => request('POST', '/api/github-app/manifest', { organization }),
  githubAppRepos: () => request('GET', '/api/github-app/repositories'),
  deleteGitHubApp: () => request('DELETE', '/api/github-app'),
  webhookSecret: (id) => request('GET', `/api/sites/${id}/webhook-secret`),
  setDeployScript: (id, script, timeoutMinutes) =>
    request('PUT', `/api/sites/${id}/deploy-script`, { script, timeout_minutes: timeoutMinutes }),
  deploy: (id) => request('POST', `/api/sites/${id}/deploy`),
  deployments: (id) => request('GET', `/api/sites/${id}/deployments`),
  siteEnv: (id) => request('GET', `/api/sites/${id}/env`),
  saveSiteEnv: (id, content) => request('PUT', `/api/sites/${id}/env`, { content }),
  issueSSL: (id, email) => request('POST', `/api/sites/${id}/ssl`, { email }),
  deleteSite: (id, deleteFiles) => request('DELETE', `/api/sites/${id}${deleteFiles ? '?delete_files=true' : ''}`),
  job: (id, after = 0) => request('GET', `/api/jobs/${id}?after=${after}`),
}
