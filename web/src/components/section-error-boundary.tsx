"use client";

import * as React from "react";

import { AlertTriangleIcon, RotateCcwIcon } from "lucide-react";

import { Button } from "@/components/ui/button";

interface Props {
  name?: string;
  resetKey?: string | number;
  children: React.ReactNode;
}

interface State {
  error: Error | null;
}

/**
 * 局部视图错误边界：用于包裹高复杂度的图谱、会话流、Markdown 或流量解析面板，
 * 避免单个 Tab 异常导致整个工作台白屏。
 */
export class SectionErrorBoundary extends React.Component<Props, State> {
  state: State = { error: null };

  static getDerivedStateFromError(error: Error): State {
    return { error };
  }

  componentDidUpdate(prevProps: Props) {
    if (this.state.error && prevProps.resetKey !== this.props.resetKey) {
      this.setState({ error: null });
    }
  }

  private handleReset = () => {
    this.setState({ error: null });
  };

  render() {
    const { error } = this.state;
    if (!error) return this.props.children;
    return (
      <div
        role="alert"
        className="flex flex-col items-start gap-3 rounded-lg border border-destructive/30 bg-destructive/5 p-5 text-sm"
      >
        <div className="flex items-center gap-2 font-medium text-destructive">
          <AlertTriangleIcon className="size-4 shrink-0" />
          <span>{this.props.name ? `「${this.props.name}」渲染异常` : "模块渲染异常"}</span>
        </div>
        <p className="text-muted-foreground text-xs">
          该局部视图遇到未捕获异常，其余页面与后台任务不受影响。可尝试重置此视图。
        </p>
        {error.message && (
          <pre className="max-h-36 w-full overflow-auto whitespace-pre-wrap break-all rounded border bg-background/80 p-2.5 font-mono text-xs">
            {error.message}
          </pre>
        )}
        <Button type="button" size="sm" variant="outline" onClick={this.handleReset}>
          <RotateCcwIcon className="size-3.5" />
          重试此视图
        </Button>
      </div>
    );
  }
}
