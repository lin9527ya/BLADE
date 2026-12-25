"use client";

import * as React from "react";

import Link from "next/link";
import { usePathname, useRouter, useSearchParams } from "next/navigation";

import { AnchorIcon, ArrowUpRightIcon, FolderOpenIcon, KeyRoundIcon } from "lucide-react";

import { WorkspacePanel } from "@/app/(main)/function/audit/_components/workspace-panel";
import { CredentialsSection } from "@/app/(main)/function/loot/_components/credentials-panel";
import { FootholdsSection } from "@/app/(main)/function/loot/_components/footholds-panel";
import { Button } from "@/components/ui/button";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";

type SubView = "credentials" | "footholds" | "workspace";

function parseSubView(raw: string | null): SubView {
  if (raw === "footholds" || raw === "workspace") return raw;
  return "credentials";
}

export function LootWorkspaceTab({ taskId }: { taskId: string }) {
  const router = useRouter();
  const pathname = usePathname();
  const searchParams = useSearchParams();
  const subParam = searchParams.get("sub");
  const [sub, setSub] = React.useState<SubView>(() => parseSubView(subParam));

  React.useEffect(() => {
    if (subParam) setSub(parseSubView(subParam));
  }, [subParam]);

  const changeSub = (value: string) => {
    const nextSub = parseSubView(value);
    setSub(nextSub);
    const next = new URLSearchParams(searchParams.toString());
    next.set("sub", nextSub);
    router.replace(`${pathname}?${next.toString()}`, { scroll: false });
  };

  return (
    <div className="flex flex-col gap-4">
      <Tabs value={sub} onValueChange={changeSub}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <TabsList>
            <TabsTrigger value="credentials">
              <KeyRoundIcon className="mr-1.5 size-3.5" />
              在手凭据
            </TabsTrigger>
            <TabsTrigger value="footholds">
              <AnchorIcon className="mr-1.5 size-3.5" />
              据点与隧道
            </TabsTrigger>
            <TabsTrigger value="workspace">
              <FolderOpenIcon className="mr-1.5 size-3.5" />
              任务工作区
            </TabsTrigger>
          </TabsList>
          <div className="flex items-center gap-2">
            <Button asChild size="sm" variant="outline">
              <Link href={`/function/loot?task=${encodeURIComponent(taskId)}`}>
                全局战果工作台
                <ArrowUpRightIcon data-icon="inline-end" />
              </Link>
            </Button>
            <Button asChild size="sm" variant="outline">
              <Link href={`/function/workspace?path=${encodeURIComponent(`tasks/${taskId}`)}`}>
                全局工作空间
                <ArrowUpRightIcon data-icon="inline-end" />
              </Link>
            </Button>
          </div>
        </div>

        <TabsContent value="credentials" className="mt-4">
          <CredentialsSection fixedTaskId={taskId} />
        </TabsContent>
        <TabsContent value="footholds" className="mt-4">
          <FootholdsSection fixedTaskId={taskId} />
        </TabsContent>
        <TabsContent value="workspace" className="mt-4">
          <WorkspacePanel rootPath={`tasks/${taskId}`} embedded />
        </TabsContent>
      </Tabs>
    </div>
  );
}
