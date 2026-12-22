import js from '@eslint/js'
import globals from 'globals'
import reactHooks from 'eslint-plugin-react-hooks'
import reactRefresh from 'eslint-plugin-react-refresh'
import tseslint from 'typescript-eslint'

export default tseslint.config(
  { ignores: ['**/dist', 'node_modules'] },
  {
    extends: [js.configs.recommended, ...tseslint.configs.recommended],
    files: ['**/*.{ts,tsx}'],
    languageOptions: {
      ecmaVersion: 2020,
      globals: globals.browser,
    },
    plugins: {
      'react-hooks': reactHooks,
      'react-refresh': reactRefresh,
    },
    rules: {
      ...reactHooks.configs.recommended.rules,
      // eslint-plugin-react-hooks 7 ajoute à « recommended » les règles du
      // React Compiler (purity, set-state-in-effect, refs, use-memo, globals…).
      // Elles sont en erreur : le code les respecte, aucune dérogation globale.
      // Une exception ponctuelle passe par un eslint-disable-next-line justifié.
      'react-refresh/only-export-components': [
        'warn',
        { allowConstantExport: true },
      ],
      // Nothing below 12 px: use text-xs or above.
      'no-restricted-syntax': [
        'error',
        ...['Literal[value=', 'TemplateElement[value.raw='].map((node) => ({
          selector: `${node}/text-\\[((\\d|1[01])(\\.\\d+)?px|0?\\.([0-6]\\d*|7([0-4]\\d*)?)r?em)\\]/]`,
          message: 'Font sizes below 12px are not readable: use text-xs or larger',
        })),
      ],
      '@typescript-eslint/no-unused-vars': [
        'error',
        {
          argsIgnorePattern: '^_',
          varsIgnorePattern: '^_',
          caughtErrorsIgnorePattern: '^_',
        },
      ],
    },
  },
)
