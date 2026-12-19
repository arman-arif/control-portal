import { useCallback, useEffect, useRef, useState } from 'react'

// usePolling calls load() now and then every `interval` ms while mounted.
// A change of `key` loads again at once, for a load that depends on data that
// arrives later (such as a site's server).
export function usePolling(load, interval, key) {
  const [data, setData] = useState(null)
  const [error, setError] = useState(null)
  const loadRef = useRef(load)
  loadRef.current = load

  const refresh = useCallback(async () => {
    try {
      setData(await loadRef.current())
      setError(null)
    } catch (err) {
      setError(err)
    }
  }, [])

  useEffect(() => {
    refresh()
    const t = setInterval(refresh, interval)
    return () => clearInterval(t)
  }, [refresh, interval, key])

  return { data, error, refresh, setData }
}
