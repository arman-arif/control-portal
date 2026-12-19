// Passkeys: the panel sends WebAuthn options with binary fields as
// base64url strings and wants the browser's answer the same way.

const toBuf = (s) => {
  const b64 = s.replace(/-/g, '+').replace(/_/g, '/') + '='.repeat((4 - (s.length % 4)) % 4)
  return Uint8Array.from(atob(b64), (c) => c.charCodeAt(0)).buffer
}

const toB64 = (buf) =>
  btoa(String.fromCharCode(...new Uint8Array(buf)))
    .replace(/\+/g, '-')
    .replace(/\//g, '_')
    .replace(/=+$/, '')

const withIds = (list) => (list || []).map((c) => ({ ...c, id: toBuf(c.id) }))

export const passkeysSupported = () => typeof window.PublicKeyCredential === 'function' && !!navigator.credentials

// A friendlier message for the browser's errors.
function explain(err) {
  if (err?.name === 'NotAllowedError') return new Error('The passkey prompt was closed or timed out. Try again, or use another method.')
  if (err?.name === 'InvalidStateError') return new Error('This passkey is already added.')
  if (err?.name === 'SecurityError') return new Error("The browser refused: passkeys only work at the panel's own address, on HTTPS.")
  return err
}

// createPasskey runs navigator.credentials.create with the panel's options.
export async function createPasskey(options) {
  const pk = options.publicKey
  let cred
  try {
    cred = await navigator.credentials.create({
      publicKey: {
        ...pk,
        challenge: toBuf(pk.challenge),
        user: { ...pk.user, id: toBuf(pk.user.id) },
        excludeCredentials: withIds(pk.excludeCredentials),
      },
    })
  } catch (err) {
    throw explain(err)
  }
  return {
    id: cred.id,
    rawId: toB64(cred.rawId),
    type: cred.type,
    authenticatorAttachment: cred.authenticatorAttachment || undefined,
    clientExtensionResults: cred.getClientExtensionResults(),
    response: {
      attestationObject: toB64(cred.response.attestationObject),
      clientDataJSON: toB64(cred.response.clientDataJSON),
      transports: cred.response.getTransports ? cred.response.getTransports() : [],
    },
  }
}

// getPasskey runs navigator.credentials.get with the panel's options.
export async function getPasskey(options) {
  const pk = options.publicKey
  let cred
  try {
    cred = await navigator.credentials.get({
      publicKey: { ...pk, challenge: toBuf(pk.challenge), allowCredentials: withIds(pk.allowCredentials) },
    })
  } catch (err) {
    throw explain(err)
  }
  return {
    id: cred.id,
    rawId: toB64(cred.rawId),
    type: cred.type,
    authenticatorAttachment: cred.authenticatorAttachment || undefined,
    clientExtensionResults: cred.getClientExtensionResults(),
    response: {
      authenticatorData: toB64(cred.response.authenticatorData),
      clientDataJSON: toB64(cred.response.clientDataJSON),
      signature: toB64(cred.response.signature),
      userHandle: cred.response.userHandle ? toB64(cred.response.userHandle) : undefined,
    },
  }
}
