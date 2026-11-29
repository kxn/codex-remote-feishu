import { useCallback, useEffect, useState } from "react";
import { requestJSON, userFacingError } from "../../lib/api";
import type { TeamRoleKitResponse, TeamRoleKitSnapshot } from "../../lib/types";

type TeamRoleKitPanelProps = {
  roleId: string;
  expanded: boolean;
};

export function TeamRoleKitPanel({ roleId, expanded }: TeamRoleKitPanelProps) {
  const [kit, setKit] = useState<TeamRoleKitSnapshot | null>(null);
  const [loading, setLoading] = useState(false);
  const [busyKey, setBusyKey] = useState("");
  const [error, setError] = useState("");

  const fetchKit = useCallback(async (targetRoleId: string, cancelled?: () => boolean) => {
    setLoading(true);
    setError("");
    try {
      const res = await requestJSON<TeamRoleKitResponse>(
        `/api/admin/team/roles/${encodeURIComponent(targetRoleId)}/kit`,
      );
      if (!cancelled?.()) {
        setKit(res.kit);
      }
    } catch (err) {
      if (!cancelled?.()) {
        setError(userFacingError(err, "读取角色专属技能与工具失败。"));
      }
    } finally {
      if (!cancelled?.()) {
        setLoading(false);
      }
    }
  }, []);

  useEffect(() => {
    setKit(null);
    setError("");
    if (!expanded || !roleId) {
      return;
    }
    let aborted = false;
    void fetchKit(roleId, () => aborted);
    return () => {
      aborted = true;
    };
  }, [expanded, roleId, fetchKit]);

  async function handleDeleteSkill(dirName: string) {
    setBusyKey(`skill:${dirName}`);
    setError("");
    try {
      const res = await requestJSON<TeamRoleKitResponse>(
        `/api/admin/team/roles/${encodeURIComponent(roleId)}/kit/skills/${encodeURIComponent(dirName)}`,
        { method: "DELETE" },
      );
      setKit(res.kit);
    } catch (err) {
      setError(userFacingError(err, "删除专属技能失败。"));
    } finally {
      setBusyKey("");
    }
  }

  async function handleDeleteTool(name: string) {
    setBusyKey(`tool:${name}`);
    setError("");
    try {
      const res = await requestJSON<TeamRoleKitResponse>(
        `/api/admin/team/roles/${encodeURIComponent(roleId)}/kit/tools/${encodeURIComponent(name)}`,
        { method: "DELETE" },
      );
      setKit(res.kit);
    } catch (err) {
      setError(userFacingError(err, "删除专属工具失败。"));
    } finally {
      setBusyKey("");
    }
  }

  const skills = kit?.skills ?? [];
  const tools = kit?.tools ?? [];
  const isEmpty = !loading && kit !== null && skills.length === 0 && tools.length === 0;

  return (
    <div className="role-kit-panel">
      <div className="role-kit-head">
        <div>
          <strong>角色专属技能与工具</strong>
          <small className="field-hint">
            仅对该角色可见，跨群自动携带，不污染其他角色或全局环境。
          </small>
        </div>
        <button
          className="ghost-button"
          disabled={loading || busyKey !== ""}
          type="button"
          onClick={() => void fetchKit(roleId)}
        >
          {loading ? "读取中…" : "刷新"}
        </button>
      </div>

      {error ? (
        <div className="notice-banner danger compact" role="alert">
          {error}
        </div>
      ) : null}

      {loading && kit === null ? (
        <div className="loading-line">
          <span className="spinner" />
          正在读取专属技能与工具…
        </div>
      ) : isEmpty ? (
        <div className="role-kit-empty">
          尚未安装专属技能或工具。开启「私聊固定为角色模式」后，直接私聊该机器人让它安装所需工具并生成技能。
        </div>
      ) : kit ? (
        <div className="role-kit-sections">
          <div className="role-kit-group">
            <div className="role-kit-group-title">专属技能 ({skills.length})</div>
            {skills.length === 0 ? (
              <div className="field-hint">暂无专属技能</div>
            ) : (
              <ul className="role-kit-list">
                {skills.map((skill) => {
                  const key = `skill:${skill.dirName}`;
                  return (
                    <li key={skill.dirName} className="role-kit-row">
                      <div className="role-kit-meta">
                        <span className="role-kit-name">{skill.name}</span>
                        {skill.description ? (
                          <span className="role-kit-desc">{skill.description}</span>
                        ) : null}
                      </div>
                      <button
                        aria-label={`删除技能 ${skill.name}`}
                        className="ghost-button danger-text"
                        disabled={busyKey !== "" || loading}
                        type="button"
                        onClick={() => void handleDeleteSkill(skill.dirName)}
                      >
                        {busyKey === key ? "删除中…" : "删除"}
                      </button>
                    </li>
                  );
                })}
              </ul>
            )}
          </div>

          <div className="role-kit-group">
            <div className="role-kit-group-title">专属工具 ({tools.length})</div>
            {tools.length === 0 ? (
              <div className="field-hint">暂无专属工具</div>
            ) : (
              <ul className="role-kit-list">
                {tools.map((tool) => {
                  const key = `tool:${tool.name}`;
                  return (
                    <li key={tool.name} className="role-kit-row">
                      <div className="role-kit-meta">
                        <span className="role-kit-name">{tool.name}</span>
                        {!tool.executable ? (
                          <span className="role-kit-desc">未标记可执行权限</span>
                        ) : null}
                      </div>
                      <button
                        aria-label={`删除工具 ${tool.name}`}
                        className="ghost-button danger-text"
                        disabled={busyKey !== "" || loading}
                        type="button"
                        onClick={() => void handleDeleteTool(tool.name)}
                      >
                        {busyKey === key ? "删除中…" : "删除"}
                      </button>
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
        </div>
      ) : null}
    </div>
  );
}
