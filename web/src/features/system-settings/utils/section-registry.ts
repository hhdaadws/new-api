/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import type { TFunction } from 'i18next'
import type { ReactNode } from 'react'

import { ROLE } from '@/lib/roles'
import type { AuthUser } from '@/stores/auth-store'

/**
 * Section definition for settings pages
 */
export type SectionDefinition<TSettings, TExtraArgs extends unknown[] = []> = {
  id: string
  titleKey: string
  /**
   * The section relies on super-admin-only endpoints or option keys, so it is
   * hidden from navigation and rejected by route guards for other admins.
   * The backend enforces the same boundary independently.
   */
  rootOnly?: boolean
  requiresBilling?: boolean
  build: (settings: TSettings, ...extraArgs: TExtraArgs) => ReactNode
}

/**
 * Section restrictions apply in addition to the system settings permission.
 */
export function canAccessSettingsSection(
  section: { rootOnly?: boolean; requiresBilling?: boolean },
  user: AuthUser | null | undefined
): boolean {
  if (user?.role === ROLE.SUPER_ADMIN) return true
  return (
    !section.rootOnly &&
    !(section.requiresBilling && user?.show_billing === false)
  )
}

/**
 * Route-guard check: `sectionId` names a registered section the user may open.
 * Takes the registry's public `sectionIds` and `getSectionMeta` exports.
 */
export function isSettingsSectionAvailable<TSectionId extends string>(
  sectionIds: readonly TSectionId[],
  getSectionMeta: (sectionId: TSectionId) => {
    rootOnly?: boolean
    requiresBilling?: boolean
  },
  sectionId: string,
  user: AuthUser | null | undefined
): boolean {
  if (!(sectionIds as readonly string[]).includes(sectionId)) return false
  return canAccessSettingsSection(getSectionMeta(sectionId as TSectionId), user)
}

/**
 * Section registry configuration
 */
export type SectionRegistryConfig<
  TSectionId extends string,
  TSettings,
  TExtraArgs extends unknown[] = [],
> = {
  sections: readonly SectionDefinition<TSettings, TExtraArgs>[]
  defaultSection: TSectionId
  basePath: string
  /** 'query' = `${basePath}?section=${id}`, 'path' = `${basePath}/${id}` */
  urlStyle?: 'query' | 'path'
}

/**
 * Create a section registry with helper functions
 */
export function createSectionRegistry<
  TSectionId extends string,
  TSettings,
  TExtraArgs extends unknown[] = [],
>(config: SectionRegistryConfig<TSectionId, TSettings, TExtraArgs>) {
  const { sections, defaultSection, basePath, urlStyle = 'query' } = config

  type SectionId = TSectionId

  const sectionIds = sections.map((section) => section.id) as [
    SectionId,
    ...SectionId[],
  ]

  /**
   * Get sidebar items with optional badges, omitting inaccessible sections
   */
  function getSectionNavItems(
    t: TFunction,
    user?: AuthUser | null,
    badges?: Partial<Record<SectionId, string>>
  ) {
    return sections
      .filter((section) => canAccessSettingsSection(section, user))
      .map((section) => ({
        title: t(section.titleKey),
        url:
          urlStyle === 'path'
            ? `${basePath}/${section.id}`
            : `${basePath}?section=${section.id}`,
        badge: badges?.[section.id as SectionId],
      }))
  }

  /**
   * Get section content by section ID
   */
  function getSectionContent(
    sectionId: SectionId,
    settings: TSettings,
    ...extraArgs: TExtraArgs
  ) {
    return getSectionMeta(sectionId).build(settings, ...extraArgs)
  }

  function getSectionMeta(sectionId: SectionId) {
    const section =
      sections.find((item) => item.id === sectionId) ?? sections[0]
    return section
  }

  return {
    sectionIds,
    defaultSection,
    getSectionNavItems,
    getSectionContent,
    getSectionMeta,
  }
}
