// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Microsoft.UI.Xaml.Media;

namespace Fleet.App.Controls;

/// <summary>
/// The name of a section, a few quiet words beside it, and a way to more at the end.
/// </summary>
public sealed partial class SectionTitle : Grid
{
    private readonly TextBlock title = new() { Style = Paint.Style("Section"), VerticalAlignment = VerticalAlignment.Center }, more = new() { Style = Paint.Style("Quiet"), FontSize = 14, VerticalAlignment = VerticalAlignment.Center };
    private readonly HyperlinkButton link = new() { Style = Paint.Style("LinkButton"), VerticalAlignment = VerticalAlignment.Center, Visibility = Visibility.Collapsed };
    private readonly Thickness space;

    public SectionTitle()
    {
        ColumnSpacing = 7;
        space = link.Margin;
        foreach (var width in new[] { GridLength.Auto, new GridLength(1, GridUnitType.Star), GridLength.Auto }) ColumnDefinitions.Add(new ColumnDefinition { Width = width });
        SetColumn(more, 1);
        SetColumn(link, 2);
        Children.Add(title);
        Children.Add(more);
        Children.Add(link);
        link.Click += (_, _) => Followed?.Invoke();
    }

    public event Action? Followed;
    public string Title { get => title.Text; set => title.Text = value; }
    public string More { get => more.Text; set => more.Text = value; }
    public string Link { get => link.Content as string ?? ""; set { link.Content = value; link.Visibility = value.Length > 0 ? Visibility.Visible : Visibility.Collapsed; } }
}

/// <summary>Dialogs have the buttons of the rest of the app. Windows gives them a style of its own that cannot be replaced.</summary>
public static class Dialogs
{
    public static async Task<ContentDialogResult> Show(ContentDialog dialog)
    {
        dialog.Opened += (_, _) =>
        {
            foreach (var popup in VisualTreeHelper.GetOpenPopupsForXamlRoot(dialog.XamlRoot)) if (popup.Child is { } child) Round(child);
            Round(dialog);
        };
        return await dialog.ShowAsync();
    }

    private static void Round(DependencyObject item)
    {
        if (item is Button { Name: "PrimaryButton" or "SecondaryButton" or "CloseButton" } button) (button.MinHeight, button.CornerRadius, button.FontWeight, button.FontSize) = (32, new CornerRadius(8), Microsoft.UI.Text.FontWeights.Medium, 14);
        else for (var i = 0; i < VisualTreeHelper.GetChildrenCount(item); i++) Round(VisualTreeHelper.GetChild(item, i));
    }
}
