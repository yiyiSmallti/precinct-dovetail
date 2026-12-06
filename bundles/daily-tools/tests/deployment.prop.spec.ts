// Property tests generalising fixed bugs; see docs/property-tests.md for the
// inventory (fix ids in brackets). Named *.prop.spec.ts to match vitest's
// include glob (tests/**/*.spec.ts).
import fc from 'fast-check'
import { posix, win32 } from 'node:path'
import { describe, expect, it } from 'vitest'
import '../src/dsh/runtime.ts'
import { absolutePattern } from '../src/deployment.ts'

// Path-like strings: drive letters, both slashes, UNC prefixes, dots, colons.
const pathLike = fc.array(fc.constantFrom('C', 'z', ':', '\\', '/', '.', 'srv', 'state', ' ', '\\\\', '//'), { maxLength: 8 }).map(parts => parts.join(''))

describe('deployment properties', () => {
  // [B23 B24] A configured stateDir (and the other absolute-path settings) is accepted exactly when the platform's own
  // path.isAbsolute accepts it: C:\…, C:/…, \…, /… and \\server\share… on Windows, not C:dir; /… on POSIX.
  it('absolutePattern agrees with path.isAbsolute on both platforms', () => {
    fc.assert(fc.property(pathLike, p => {
      expect(absolutePattern('win32').test(p), `win32 ${JSON.stringify(p)}`).toBe(win32.isAbsolute(p))
      expect(absolutePattern('linux').test(p), `linux ${JSON.stringify(p)}`).toBe(posix.isAbsolute(p))
      expect(absolutePattern('darwin').test(p), `darwin ${JSON.stringify(p)}`).toBe(posix.isAbsolute(p))
    }), { numRuns: 500 })
  })
})
