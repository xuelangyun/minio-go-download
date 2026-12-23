import React from 'react';
import CodeMirror from '@uiw/react-codemirror';
import { PostgreSQL, sql } from '@codemirror/lang-sql';
import type { PgTableMeta } from '../../types/query';
import { useAppStore } from '../../stores/appStore';

/** CodeMirror 6 SQL 编辑器属性 */
export interface SqlEditorPanelProps {
  /** SQL 正文 */
  value: string;
  /** PG 表与字段元数据（用于构建自动补全 schema） */
  tables: PgTableMeta[];
  /** 值变更回调 */
  onChange: (val: string) => void;
}

/** 基于 CodeMirror 6 的 PostgreSQL 语法高亮与表/列自动补全编辑器 */
export const SqlEditorPanel: React.FC<SqlEditorPanelProps> = ({ value, tables, onChange }) => {
  const resolvedTheme = useAppStore((s) => s.resolvedTheme);
  const extensions = React.useMemo(() => {
    const schema: Record<string, string[]> = {};
    for (const t of tables) {
      const cols = t.columns.map((c) => c.name);
      schema[t.name] = cols;
      schema[`public.${t.name}`] = cols;
    }
    return [
      sql({
        dialect: PostgreSQL,
        schema,
        upperCaseKeywords: true,
      }),
    ];
  }, [tables]);

  return (
    <div style={{ border: '1px solid var(--border-strong)', borderRadius: 6, overflow: 'hidden' }}>
      <CodeMirror
        value={value}
        height="210px"
        theme={resolvedTheme}
        extensions={extensions}
        onChange={(v) => onChange(v)}
        basicSetup={{
          lineNumbers: true,
          highlightActiveLine: true,
          autocompletion: true,
          foldGutter: true,
        }}
      />
    </div>
  );
};
