import {onMounted, onUnmounted, ref, shallowRef} from 'vue'
import {guardApi} from '../api'

// A status is a full snapshot, not a patch. Never carry over omitted fields or
// show boxes on the newest camera image if its analysis has already expired.
export function useGuardSnapshot(onStatus, source = guardApi) {
  const status = shallowRef({faces: [], persons: [], trusted_employee_ids: []})
  const frame = ref('')
  const unavailable = ref(false)
  let active, timer

  function publish(data, url = '') {
    const previous = frame.value
    frame.value = url
    if (previous && previous !== url) URL.revokeObjectURL(previous)
    status.value = {
      ...data,
      faces: data.faces || [],
      persons: data.persons || [],
      trusted_employee_ids: data.trusted_employee_ids || [],
    }
  }

  async function refresh() {
    active?.abort()
    const controller = new AbortController()
    active = controller
    const timeout = setTimeout(() => controller.abort(), 5000)
    let url = ''
    try {
      const data = await source.status(controller.signal)
      if (active !== controller) return
      if (data.running && data.has_frame && data.analysis_id) {
        if (data.analysis_id === status.value.analysis_id && frame.value) {
          url = frame.value
        } else {
          try {
            const blob = await source.frame(data.analysis_id, controller.signal)
            const image = new Image()
            url = URL.createObjectURL(blob)
            image.src = url
            await image.decode()
          } catch {
            // A missing image shouldn't suppress the decision or countdown.
            if (url) URL.revokeObjectURL(url)
            url = ''
          }
        }
      }
      if (active !== controller) {
        if (url) URL.revokeObjectURL(url)
        return
      }
      unavailable.value = false
      publish(data, url)
      onStatus?.(status.value)
    } catch {
      if (active === controller) {
        unavailable.value = true
        publish({})
      }
    } finally {
      clearTimeout(timeout)
      if (active === controller) active = null
    }
  }

  onMounted(() => {
    refresh()
    timer = setInterval(() => { if (!active) refresh() }, 1000)
  })
  onUnmounted(() => {
    clearInterval(timer)
    active?.abort()
    active = null
    if (frame.value) URL.revokeObjectURL(frame.value)
  })
  return {status, frame, unavailable, refresh}
}
