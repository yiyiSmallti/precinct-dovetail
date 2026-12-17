import { serve } from './stdio.mjs'
import { desktop, tools } from './desktop.mjs'
import { openDriver } from './driver.mjs'
import { consent } from './consent.mjs'

const runtime = desktop(consent, openDriver)
serve(tools, runtime.execute, runtime.close, runtime.endTurn)
