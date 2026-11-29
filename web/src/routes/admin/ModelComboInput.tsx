import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import { formatTokenCount, lookupModelCard } from "../../lib/modelCards";
import type { ModelCard } from "../../lib/types";

export interface ModelOption {
  id: string;
  card?: ModelCard;
}

export interface ModelComboInputProps {
  id?: string;
  label: string;
  value: string;
  placeholder?: string;
  options: ModelOption[];
  modelCards: ModelCard[];
  disabled?: boolean;
  required?: boolean;
  action?: ReactNode;
  hint?: ReactNode;
  onChange: (nextValue: string) => void;
}

export function ModelComboInput({
  id,
  label,
  value,
  placeholder,
  options,
  modelCards,
  disabled,
  required,
  action,
  hint,
  onChange,
}: ModelComboInputProps) {
  const autoId = useId();
  const inputId = id || `model-combo-${autoId}`;
  const listboxId = `${inputId}-listbox`;
  const rootRef = useRef<HTMLDivElement | null>(null);
  const [open, setOpen] = useState(false);
  const [filterEnabled, setFilterEnabled] = useState(false);
  const [activeIndex, setActiveIndex] = useState(-1);

  const mergedOptions = useMemo(() => {
    const seen = new Set<string>();
    const list: ModelOption[] = [];
    for (const opt of options) {
      const trimmed = opt.id.trim();
      if (!trimmed || seen.has(trimmed)) {
        continue;
      }
      seen.add(trimmed);
      list.push({
        id: trimmed,
        card: opt.card ?? lookupModelCard(modelCards, trimmed).card,
      });
    }
    if (options.length === 0) {
      for (const card of modelCards) {
        if (card.prefixes && card.prefixes.length > 0 && card.id.endsWith("-family")) {
          continue;
        }
        if (!seen.has(card.id)) {
          seen.add(card.id);
          list.push({ id: card.id, card });
        }
        if (list.length >= 24) {
          break;
        }
      }
    }
    return list;
  }, [modelCards, options]);

  const filteredOptions = useMemo(() => {
    const q = value.trim().toLowerCase();
    if (!filterEnabled || !q) {
      return mergedOptions.slice(0, 60);
    }
    const matches = mergedOptions.filter(
      (opt) =>
        opt.id.toLowerCase().includes(q) ||
        (opt.card?.displayName.toLowerCase().includes(q) ?? false),
    );
    return matches.slice(0, 60);
  }, [filterEnabled, mergedOptions, value]);

  useEffect(() => {
    function handleOutside(event: MouseEvent) {
      if (rootRef.current && !rootRef.current.contains(event.target as Node)) {
        setOpen(false);
        setFilterEnabled(false);
      }
    }
    document.addEventListener("mousedown", handleOutside);
    return () => document.removeEventListener("mousedown", handleOutside);
  }, []);

  function commitSelection(nextID: string) {
    onChange(nextID);
    setOpen(false);
    setFilterEnabled(false);
    setActiveIndex(-1);
  }

  return (
    <div className="field" ref={rootRef}>
      <label className="field-label" htmlFor={inputId}>
        {label}
        {required ? (
          <>
            {" "}
            <em className="field-required">*</em>
          </>
        ) : null}
      </label>
      <div className="model-combo-row">
        <div className="model-combo-control">
          <input
            aria-autocomplete="list"
            aria-controls={listboxId}
            aria-expanded={open}
            aria-label={label}
            disabled={disabled}
            id={inputId}
            placeholder={placeholder}
            role="combobox"
            type="text"
            value={value}
            onChange={(event) => {
              onChange(event.target.value);
              setFilterEnabled(true);
              setOpen(true);
              setActiveIndex(-1);
            }}
            onKeyDown={(event) => {
              if (!open && (event.key === "ArrowDown" || event.key === "ArrowUp")) {
                setOpen(true);
                setFilterEnabled(false);
                event.preventDefault();
                return;
              }
              if (!open || filteredOptions.length === 0) {
                return;
              }
              if (event.key === "ArrowDown") {
                event.preventDefault();
                setActiveIndex((idx) => (idx + 1) % filteredOptions.length);
              } else if (event.key === "ArrowUp") {
                event.preventDefault();
                setActiveIndex((idx) =>
                  idx <= 0 ? filteredOptions.length - 1 : idx - 1,
                );
              } else if (event.key === "Enter" && activeIndex >= 0) {
                event.preventDefault();
                commitSelection(filteredOptions[activeIndex].id);
              } else if (event.key === "Escape") {
                setOpen(false);
                setFilterEnabled(false);
              }
            }}
          />
          <button
            aria-label={`展开${label}列表`}
            className="model-combo-toggle"
            disabled={disabled || mergedOptions.length === 0}
            tabIndex={-1}
            type="button"
            onClick={() => {
              setFilterEnabled(false);
              setOpen((prev) => !prev);
            }}
          >
            ▾
          </button>
          {open && filteredOptions.length > 0 ? (
            <ul className="model-combo-menu" id={listboxId} role="listbox">
              {filteredOptions.map((opt, idx) => (
                <li key={opt.id} role="option" aria-selected={opt.id === value}>
                  <button
                    className={`model-combo-option${idx === activeIndex ? " active" : ""}`}
                    type="button"
                    onMouseDown={(event) => {
                      event.preventDefault();
                      commitSelection(opt.id);
                    }}
                  >
                    <span className="model-combo-option-id">{opt.id}</span>
                    {opt.card ? (
                      <span className="model-combo-option-meta">
                        {[
                          formatTokenCount(opt.card.contextWindow),
                          opt.card.vision ? "视觉" : "",
                        ]
                          .filter(Boolean)
                          .join(" · ")}
                      </span>
                    ) : null}
                  </button>
                </li>
              ))}
            </ul>
          ) : null}
        </div>
        {action}
      </div>
      {hint ? <div className="model-card-hint">{hint}</div> : null}
    </div>
  );
}
