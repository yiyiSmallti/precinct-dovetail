// Use a distinct MV3 entry point so an upgraded unpacked extension cannot
// reuse the persisted pre-browser-scope service worker on profile startup.
import './worker.js'
