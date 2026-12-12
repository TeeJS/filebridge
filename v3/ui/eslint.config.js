import js from '@eslint/js'
import ts from 'typescript-eslint'
import vue from 'eslint-plugin-vue'

export default ts.config(
  js.configs.recommended,
  ...ts.configs.recommended,
  ...vue.configs['flat/recommended'],
  {
    files: ['**/*.vue'],
    languageOptions: { parserOptions: { parser: ts.parser } },
    // vue-tsc checks runtime names and DOM types in these TypeScript SFCs.
    // Core no-undef misclassifies their TypeScript-only DOM type references.
    rules: { 'vue/multi-word-component-names': 'off', 'no-undef': 'off' },
  },
  { ignores: ['../internal/webui/dist/**'] },
)
