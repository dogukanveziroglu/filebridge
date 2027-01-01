import { defineConfig } from 'vitest/config'
import { realEngine } from './dev/engine'
import { licences } from './dev/licences'

export default defineConfig(({ command, mode }) => {
  const home = process.env['FILEBRIDGE_HOME']
  const useEngine = command === 'serve' && mode === 'development'
  if (useEngine && !home) {
    throw new Error('Set FILEBRIDGE_HOME to that of a running engine, or use the fake one: npm run dev -- --mode fake')
  }
  return {
    plugins: useEngine && home ? [realEngine(home)] : [licences()],
    // The licence of React asks for its notice in every copy.
    esbuild: { jsx: 'automatic', legalComments: 'eof' },
    server: {
      host: '127.0.0.1',
      // The tests compare the types with those of the engine, one folder up.
      fs: { allow: ['..'] },
    },
    build: {
      // Small files stay files. As data: addresses they would need an exception in the
      // content security policy.
      assetsInlineLimit: 0,
    },
    test: {
      include: ['src/**/*.test.{ts,tsx}', 'dev/*.test.ts'],
      environment: 'happy-dom',
      setupFiles: ['src/test/setup.ts'],
      // The computers of the CI can be ten times slower than that of a developer.
      testTimeout: 60_000,
      restoreMocks: true,
      // Without "include", tests see empty style sheets, also with ?raw.
      css: { include: /./, modules: { classNameStrategy: 'non-scoped' } },
    },
  }
})
